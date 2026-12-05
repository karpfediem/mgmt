// SPDX-License-Identifier: GPL-3.0-only
// Copyright (C) karpfen
// Ported from mcl-lsp/internal/mgmtcatalog/catalog.go.

package main

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"path"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/tools/go/packages"
)

const functionRegistry = "github.com/purpleidea/mgmt/lang/funcs"

type Catalog struct {
	Modules         []Module
	TopLevelSymbols []Symbol
	Resources       []Resource
	MetaFields      []ResourceField
}

type Module struct {
	ImportPath       string
	SourceDir        string
	Symbols          []Symbol
}

type Symbol struct {
	Name       string
	Kind       string
	SourceFile string
	SourceLine int
	Summary    string
}

type Resource struct {
	Kind       string
	TypeName   string
	SourceFile string
	SourceLine int
	Summary    string
	Fields     []ResourceField
}

type ResourceField struct {
	Name       string
	SourceFile string
	SourceLine int
	Summary    string
	Required   *bool `json:",omitempty"`
}

type parsedFile struct {
	repoPath   string
	astFile    *ast.File
}

type packageData struct {
	repoDir      string
	importPath   string
	pkg          *packages.Package
	files        []parsedFile
	typeComments map[string]string
	funcComments map[string]string
}

func Build(root string) (*Catalog, error) {
	corePackages, err := loadCorePackages(root)
	if err != nil {
		return nil, err
	}
	moduleCatalog, topLevelSymbols := collectModules(corePackages)
	resources, err := collectResources(root)
	if err != nil {
		return nil, err
	}
	metaFields, err := collectMetaDocs(root)
	if err != nil {
		return nil, fmt.Errorf("collect resource meta docs: %w", err)
	}

	catalog := &Catalog{
		Modules:         moduleCatalog,
		TopLevelSymbols: topLevelSymbols,
		Resources:       resources,
		MetaFields:      metaFields,
	}
	return catalog, nil
}

func loadCorePackages(root string) (map[string]*packageData, error) {
	loaded, err := loadSyntaxPackages(root, "./lang/core/...")
	if err != nil {
		return nil, err
	}

	byImportPath := map[string]*packageData{}
	for _, pkg := range loaded {
		data, err := packageDataFromLoadedPackage(root, pkg)
		if err != nil {
			return nil, err
		}
		for _, file := range data.files {
			collectFuncComments(data, file.astFile)
		}
		byImportPath[data.importPath] = data
	}
	return byImportPath, nil
}

func collectModules(packages map[string]*packageData) ([]Module, []Symbol) {
	moduleMap := map[string]*Module{}
	var topLevel []Symbol
	for _, pkg := range packages {
		for _, file := range pkg.files {
			ast.Inspect(file.astFile, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				reg, ok := parseRegisterCall(pkg, call)
				if !ok {
					return true
				}
				modulePath := ""
				if reg.moduleExpr != nil {
					modulePath, _ = constantStringValue(pkg.pkg.TypesInfo.Types[reg.moduleExpr].Value)
					if modulePath == "" {
						return true // ModuleRegister always adds a module separator, even for an empty prefix.
					}
				}
				name, _ := constantStringValue(pkg.pkg.TypesInfo.Types[reg.nameExpr].Value)
				if name == "" {
					return true
				}
				if reg.moduleExpr == nil {
					if index := strings.LastIndexByte(name, '.'); index >= 0 {
						modulePath, name = name[:index], name[index+1:]
					}
				}
				symbol := Symbol{
					Name:       name,
					Kind:       reg.kind,
					SourceFile: file.repoPath,
					SourceLine: pkg.pkg.Fset.Position(call.Pos()).Line,
					Summary:    summaryForRegisterCall(pkg, reg.arg, packages),
				}
				if modulePath == "" {
					topLevel = append(topLevel, symbol)
					return true
				}
				module := moduleMap[modulePath]
				if module == nil {
					module = &Module{
						ImportPath:       modulePath,
						SourceDir:        pkg.repoDir,
					}
					moduleMap[modulePath] = module
				}
				module.Symbols = append(module.Symbols, symbol)
				return true
			})
		}
	}

	modules := make([]Module, 0, len(moduleMap))
	for _, module := range moduleMap {
		sort.Slice(module.Symbols, func(i, j int) bool {
			left := module.Symbols[i]
			right := module.Symbols[j]
			if left.Name != right.Name {
				return left.Name < right.Name
			}
			return left.SourceFile < right.SourceFile
		})
		modules = append(modules, *module)
	}
	sort.Slice(modules, func(i, j int) bool { return modules[i].ImportPath < modules[j].ImportPath })
	sort.Slice(topLevel, func(i, j int) bool {
		if topLevel[i].Name != topLevel[j].Name {
			return topLevel[i].Name < topLevel[j].Name
		}
		return topLevel[i].SourceFile < topLevel[j].SourceFile
	})
	return modules, topLevel
}

type registerCall struct {
	moduleExpr ast.Expr
	nameExpr   ast.Expr
	kind       string
	arg        ast.Expr
}

func parseRegisterCall(pkg *packageData, call *ast.CallExpr) (registerCall, bool) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return registerCall{}, false
	}
	importPath, ok := importedPackagePathForExpr(pkg.pkg.TypesInfo, sel.X)
	if !ok {
		return registerCall{}, false
	}
	if !isMgmtSymbolRegisterImport(importPath) {
		return registerCall{}, false
	}
	switch sel.Sel.Name {
	case "Register":
		if len(call.Args) < 2 {
			return registerCall{}, false
		}
		return registerCall{
			nameExpr:   call.Args[0],
			kind:       symbolKindForRegisterImportPath(importPath),
			arg:        call.Args[1],
		}, true
	case "ModuleRegister":
		if len(call.Args) < 3 {
			return registerCall{}, false
		}
		return registerCall{
			moduleExpr: call.Args[0],
			nameExpr:   call.Args[1],
			kind:       symbolKindForRegisterImportPath(importPath),
			arg:        call.Args[2],
		}, true
	default:
		return registerCall{}, false
	}
}

func isMgmtSymbolRegisterImport(importPath string) bool {
	return importPath == functionRegistry || strings.HasPrefix(importPath, functionRegistry+"/")
}

func symbolKindForRegisterImportPath(importPath string) string {
	if strings.HasSuffix(importPath, "/vars") {
		return "var"
	}
	return "function"
}

func registeredReturnType(pkg *packageData, arg ast.Expr) string {
	switch expr := arg.(type) {
	case *ast.FuncLit:
		for _, stmt := range expr.Body.List {
			ret, ok := stmt.(*ast.ReturnStmt)
			if !ok || len(ret.Results) == 0 {
				continue
			}
			return namedTypeNameForExpr(pkg, ret.Results[0])
		}
	default:
		return namedTypeNameForExpr(pkg, expr)
	}
	return ""
}

func summaryForRegisterCall(pkg *packageData, arg ast.Expr, packages map[string]*packageData) string {
	info := pkg.pkg.TypesInfo
	if obj := namedTypeObject(info.TypeOf(arg)); obj != nil && obj.Pkg() != nil &&
		obj.Name() == "Scaffold" && isMgmtSymbolRegisterImport(obj.Pkg().Path()) {
		doc := scaffoldDocTarget(arg)
		switch expr := ast.Unparen(doc).(type) {
		case *ast.Ident:
			if fn, ok := info.Uses[expr].(*types.Func); ok {
				return functionSummary(fn, packages)
			}
		case *ast.SelectorExpr:
			if fn, ok := info.Uses[expr.Sel].(*types.Func); ok {
				return functionSummary(fn, packages)
			}
		}
		if obj := namedTypeObject(info.TypeOf(doc)); obj != nil && obj.Pkg() != nil {
			if owner := packages[obj.Pkg().Path()]; owner != nil {
				return owner.typeComments[obj.Name()]
			}
		}
		return ""
	}
	return pkg.typeComments[registeredReturnType(pkg, ast.Unparen(arg))]
}

func scaffoldDocTarget(arg ast.Expr) ast.Expr {
	expr := ast.Unparen(arg)
	if address, ok := expr.(*ast.UnaryExpr); ok && address.Op == token.AND {
		expr = ast.Unparen(address.X)
	}
	literal, ok := expr.(*ast.CompositeLit)
	if !ok {
		return nil
	}
	var implementation ast.Expr
	for _, field := range literal.Elts {
		entry, ok := field.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		key, ok := entry.Key.(*ast.Ident)
		if !ok {
			continue
		}
		switch key.Name {
		case "D": // The scaffold can explicitly override the implementation's docs.
			if ident, ok := ast.Unparen(entry.Value).(*ast.Ident); !ok || ident.Name != "nil" {
				return entry.Value
			}
		case "F":
			implementation = entry.Value
		}
	}
	return implementation
}

func functionSummary(fn *types.Func, packages map[string]*packageData) string {
	if owner := packages[fn.Pkg().Path()]; owner != nil {
		return owner.funcComments[fn.Origin().FullName()]
	}
	return ""
}

func collectFuncComments(pkg *packageData, file *ast.File) {
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Doc == nil {
			continue
		}
		obj, ok := pkg.pkg.TypesInfo.Defs[fn.Name].(*types.Func)
		if !ok {
			continue
		}
		if summary := cleanCommentGroup(fn.Doc); summary != "" {
			if pkg.funcComments == nil {
				pkg.funcComments = make(map[string]string)
			}
			pkg.funcComments[obj.FullName()] = summary
		}
	}
}

func collectTypeComments(out map[string]string, file *ast.File) {
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.TYPE {
			continue
		}
		for _, spec := range gen.Specs {
			typeSpec, ok := spec.(*ast.TypeSpec)
			if !ok {
				continue
			}
			summary := cleanCommentGroup(typeSpec.Doc)
			if summary == "" {
				summary = cleanCommentGroup(gen.Doc)
			}
			if summary != "" {
				out[typeSpec.Name.Name] = summary
			}
		}
	}
}

func loadSyntaxPackages(root string, patterns ...string) ([]*packages.Package, error) {
	loaded, err := loadSyntaxPackagesMode(root, patterns...)
	if err != nil {
		return nil, err
	}
	if errs := collectPackageLoadErrors(loaded, nil); len(errs) > 0 {
		return nil, fmt.Errorf("failed to load packages: %s", strings.Join(errs, "; "))
	}
	return loaded, nil
}

func loadSyntaxPackagesMode(root string, patterns ...string) ([]*packages.Package, error) {
	return packages.Load(&packages.Config{Mode: packages.LoadSyntax, Dir: root}, patterns...)
}

func collectPackageLoadErrors(loaded []*packages.Package, ignore func(string, packages.Error) bool) []string {
	var errs []string
	for _, pkg := range loaded {
		for _, pkgErr := range pkg.Errors {
			if ignore != nil && ignore(pkg.PkgPath, pkgErr) {
				continue
			}
			errs = append(errs, fmt.Sprintf("%s: %s", pkg.PkgPath, pkgErr.Msg))
		}
	}
	sort.Strings(errs)
	return errs
}

func packageDataFromLoadedPackage(root string, pkg *packages.Package) (*packageData, error) {
	files, err := parsedFilesFromLoadedPackage(root, pkg)
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("package %s had no source files", pkg.PkgPath)
	}
	repoDir := path.Dir(files[0].repoPath)
	data := &packageData{
		repoDir:      repoDir,
		importPath:   pkg.PkgPath,
		pkg:          pkg,
		files:        files,
		typeComments: map[string]string{},
	}
	for _, file := range files {
		collectTypeComments(data.typeComments, file.astFile)
	}
	return data, nil
}

func parsedFilesFromLoadedPackage(root string, pkg *packages.Package) ([]parsedFile, error) {
	files := make([]parsedFile, 0, len(pkg.Syntax))
	for _, file := range pkg.Syntax {
		repoPath, err := relSlash(root, pkg.Fset.Position(file.Pos()).Filename)
		if err != nil {
			return nil, err
		}
		files = append(files, parsedFile{
			repoPath:   repoPath,
			astFile:    file,
		})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].repoPath < files[j].repoPath })
	return files, nil
}

func collectResources(root string) ([]Resource, error) {
	// Optional resources contribute syntax even when their native
	// dependencies cannot be compiled. Only those dependency errors are
	// ignored; source and registration errors must still surface.
	loaded, err := loadSyntaxPackagesMode(root, "./engine/resources")
	if err != nil {
		return nil, err
	}
	if errs := collectPackageLoadErrors(loaded, isIgnorableResourceLoadError); len(errs) > 0 {
		return nil, fmt.Errorf("failed to load packages: %s", strings.Join(errs, "; "))
	}
	var resources []Resource
	for _, pkg := range loaded {
		structs := make(map[string]Resource)
		for _, file := range pkg.Syntax {
			for _, decl := range file.Decls {
				if gen, ok := decl.(*ast.GenDecl); ok && gen.Tok == token.TYPE {
					collectResourceStructDecls(structs, pkg.Fset, gen, root)
				}
			}
		}
		for _, file := range pkg.Syntax {
			ast.Inspect(file, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok || !isRegisterResourceCall(pkg, call) {
					return true
				}
				kind, _ := constantStringValue(pkg.TypesInfo.Types[call.Args[0]].Value)
				if kind == "" || strings.HasPrefix(kind, "_") {
					return true
				}
				if resource, ok := structs[resourceTypeFromFactory(pkg.TypesInfo, call.Args[1])]; ok {
					resource.Kind = kind
					resources = append(resources, resource)
				}
				return true
			})
		}
	}
	sort.Slice(resources, func(i, j int) bool { return resources[i].Kind < resources[j].Kind })
	return resources, nil
}

func isIgnorableResourceLoadError(pkgPath string, pkgErr packages.Error) bool {
	if pkgPath != "github.com/purpleidea/mgmt/engine/resources" {
		return false
	}
	msg := strings.ToLower(pkgErr.Msg)
	hasNativeMarker := strings.Contains(msg, "libvirt") || strings.Contains(msg, "augeas")
	if !hasNativeMarker {
		return false
	}
	return strings.Contains(msg, "pkg-config") ||
		strings.Contains(msg, "could not import c") ||
		strings.Contains(msg, "undefined: c.") ||
		strings.Contains(msg, "invalid type")
}

func collectResourceStructDecls(structs map[string]Resource, fset *token.FileSet, gen *ast.GenDecl, root string) {
	for _, spec := range gen.Specs {
		typeSpec, ok := spec.(*ast.TypeSpec)
		if !ok {
			continue
		}
		structType, ok := typeSpec.Type.(*ast.StructType)
		if !ok {
			continue
		}
		summary := cleanCommentGroup(typeSpec.Doc)
		if summary == "" {
			summary = cleanCommentGroup(gen.Doc)
		}
		fields := make([]ResourceField, 0)
		for _, field := range structType.Fields.List {
			if len(field.Names) == 0 || field.Tag == nil {
				continue
			}
			goName := field.Names[0].Name
			if !ast.IsExported(goName) {
				continue
			}
			tagValue, err := strconv.Unquote(field.Tag.Value)
			if err != nil {
				continue
			}
			langName := reflect.StructTag(tagValue).Get("lang")
			if langName == "" {
				continue
			}
			fieldSummary := cleanCommentGroup(field.Doc)
			if fieldSummary == "" {
				fieldSummary = cleanCommentGroup(field.Comment)
			}
			pos := fset.Position(field.Pos())
			fields = append(fields, ResourceField{
				Name:       langName,
				SourceFile: toPosix(root, pos.Filename),
				SourceLine: pos.Line,
				Summary:    fieldSummary,
				Required:   documentedRequiredness(fieldSummary),
			})
		}
		pos := fset.Position(typeSpec.Pos())
		structs[typeSpec.Name.Name] = Resource{
			TypeName:   typeSpec.Name.Name,
			SourceFile: toPosix(root, pos.Filename),
			SourceLine: pos.Line,
			Summary:    summary,
			Fields:     fields,
		}
	}
}

func isRegisterResourceCall(pkg *packages.Package, call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	importPath, ok := importedPackagePathForExpr(pkg.TypesInfo, sel.X)
	return ok && importPath == "github.com/purpleidea/mgmt/engine" && sel.Sel.Name == "RegisterResource"
}

func resourceTypeFromFactory(info *types.Info, expr ast.Expr) string {
	fn, ok := expr.(*ast.FuncLit)
	if !ok {
		return ""
	}
	for _, stmt := range fn.Body.List {
		ret, ok := stmt.(*ast.ReturnStmt)
		if !ok || len(ret.Results) == 0 {
			continue
		}
		return namedTypeName(info.TypeOf(ret.Results[0]))
	}
	return ""
}

func documentedRequiredness(summary string) *bool {
	summary = strings.ToLower(summary)
	switch {
	case commentSignalsOptional(summary):
		return boolPtr(false)
	case commentSignalsRequired(summary):
		return boolPtr(true)
	default:
		return nil
	}
}

func commentSignalsOptional(summary string) bool {
	for _, pattern := range []string{"optional", "if not specified", "if unspecified", "if omitted", "default is"} {
		if strings.Contains(summary, pattern) {
			return true
		}
	}
	return false
}

func commentSignalsRequired(summary string) bool {
	for _, pattern := range []string{"required", "must be specified", "must be set"} {
		if strings.Contains(summary, pattern) {
			return true
		}
	}
	return false
}

func constantStringValue(value constant.Value) (string, bool) {
	if value == nil || value.Kind() != constant.String {
		return "", false
	}
	return constant.StringVal(value), true
}

func importedPackagePathForExpr(info *types.Info, expr ast.Expr) (string, bool) {
	ident, ok := expr.(*ast.Ident)
	if !ok {
		return "", false
	}
	pkgName, ok := info.Uses[ident].(*types.PkgName)
	if !ok || pkgName.Imported() == nil {
		return "", false
	}
	return pkgName.Imported().Path(), true
}

func namedTypeNameForExpr(pkg *packageData, expr ast.Expr) string {
	if pkg == nil || pkg.pkg == nil || pkg.pkg.TypesInfo == nil {
		return ""
	}
	return namedTypeName(pkg.pkg.TypesInfo.TypeOf(expr))
}

func namedTypeName(typ types.Type) string {
	if obj := namedTypeObject(typ); obj != nil {
		return obj.Name()
	}
	return ""
}

func namedTypeObject(typ types.Type) *types.TypeName {
	for {
		switch value := types.Unalias(typ).(type) {
		case *types.Pointer:
			typ = value.Elem()
		case *types.Named:
			return value.Obj()
		default:
			return nil
		}
	}
}

func cleanCommentGroup(group *ast.CommentGroup) string {
	if group == nil {
		return ""
	}
	lines := strings.Split(group.Text(), "\n")
	var cleaned []string
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line != "" {
			cleaned = append(cleaned, line)
		}
	}
	return strings.Join(cleaned, " ")
}

func receiverTypeName(expr ast.Expr) string {
	switch value := expr.(type) {
	case *ast.StarExpr:
		return receiverTypeName(value.X)
	case *ast.Ident:
		return value.Name
	default:
		return ""
	}
}

func relSlash(root string, path string) (string, error) {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return "", err
	}
	return filepath.ToSlash(rel), nil
}

func toPosix(root string, path string) string {
	rel, err := relSlash(root, path)
	if err != nil {
		return filepath.ToSlash(path)
	}
	return rel
}

func boolPtr(value bool) *bool {
	return &value
}
