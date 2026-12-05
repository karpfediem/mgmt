// Mgmt
// Copyright (C) James Shubin and the project contributors
// Written by James Shubin <james@shubin.ca> and the project contributors
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.
//
// You should have received a copy of the GNU General Public License
// along with this program.  If not, see <https://www.gnu.org/licenses/>.
//
// Additional permission under GNU GPL version 3 section 7
//
// If you modify this program, or any covered work, by linking or combining it
// with embedded mcl code and modules (and that the embedded mcl code and
// modules which link with this program, contain a copy of their source code in
// the authoritative form) containing parts covered by the terms of any other
// license, the licensors of this program grant you additional permission to
// convey the resulting work. Furthermore, the licensors of this program grant
// the original author, James Shubin, additional permission to update this
// additional permission if he deems it necessary to achieve the goals of this
// additional permission.

package lsp

import (
	"cmp"
	_ "embed"
	"encoding/json"
	"io"
	"path"
	"slices"
	"strings"
	"sync"

	"github.com/purpleidea/mgmt/engine"
	engineUtil "github.com/purpleidea/mgmt/engine/util"
	"github.com/purpleidea/mgmt/lang/ast"
	"github.com/purpleidea/mgmt/lang/core"
	"github.com/purpleidea/mgmt/lang/embedded"
	"github.com/purpleidea/mgmt/lang/funcs"
	"github.com/purpleidea/mgmt/lang/funcs/vars"
	"github.com/purpleidea/mgmt/lang/interfaces"
	"github.com/purpleidea/mgmt/lang/parser"
	languageUtil "github.com/purpleidea/mgmt/lang/util"
)

//go:embed documentation_catalog.json
var documentationCatalogJSON []byte

type docCatalog struct {
	Hashes     map[string]string
	modules    map[string]*docModule
	top        []docSymbol
	resources  map[string]*docResource
	metaFields []docField
}

type docModule struct {
	ImportPath, DefaultNamespace, SourceDir string
	Symbols                                 []docSymbol
	assets                                  []string
	embedded                                bool
	loaded                                  sync.Once
}

type docSymbol struct {
	Name, Kind, Summary, SourceFile string
	SourceLine                      int
	signatures                      func() []string
	variableType                    func() string
	classContract                   func() []docClassParam
}

type docResource struct {
	Kind, TypeName, Summary, SourceFile string
	SourceLine                          int
	Fields                              []docField
	loaded                              sync.Once
}

type docField struct {
	Name, Type, Summary, SourceFile string
	SourceLine                      int
	Required                        *bool
}

var coreDocumentationAssets = sync.OnceValue(func() []string {
	assets, _ := core.AssetNames()
	return assets
})

// Discovery also needs the compiler's native import inventory. It must not
// load source prose or parse embedded module bodies just to check an import.
var completionSystemModules = sync.OnceValue(func() map[string]bool {
	modules := make(map[string]bool)
	add := func(registryName string) {
		if name, _, qualified := strings.Cut(registryName, interfaces.ModuleSep); qualified {
			modules[name] = true
		}
	}
	for name := range funcs.Map() {
		add(name)
	}
	for name := range vars.Map() {
		add(name)
	}
	for _, asset := range coreDocumentationAssets() {
		if name := path.Dir(asset); name != "." {
			modules[name] = true
		}
	}
	for name := range embedded.ModuleNames {
		modules[name] = true
	}
	return modules
})

// Decode prose and trusted source anchors only after an editor requests docs.
// Compiler registrations, not the build asset, define the live inventory.
var nativeCatalog = sync.OnceValue(func() *docCatalog {
	var asset struct {
		Modules         []*docModule
		TopLevelSymbols []docSymbol
		Resources       []*docResource
		MetaFields      []docField
		Hashes          map[string]string
	}
	if err := json.Unmarshal(documentationCatalogJSON, &asset); err != nil {
		panic(err) // malformed generated asset is a build defect
	}
	c := &docCatalog{
		Hashes: asset.Hashes,
		modules: make(map[string]*docModule),
		resources: make(map[string]*docResource),
	}
	modules := make(map[string]*docModule, len(asset.Modules))
	for _, module := range asset.Modules {
		modules[module.ImportPath] = module
	}
	ensureModule := func(name string) *docModule {
		if m := c.modules[name]; m != nil {
			return m
		}
		m := &docModule{ImportPath: name}
		if info, err := languageUtil.ParseImportName(name); err == nil {
			m.DefaultNamespace = info.Alias
		}
		if source := modules[name]; source != nil {
			m.SourceDir = source.SourceDir
		}
		c.modules[name] = m
		return m
	}
	add := func(fullName, kind string) *docSymbol {
		module, name, qualified := strings.Cut(fullName, interfaces.ModuleSep)
		written, source := &c.top, asset.TopLevelSymbols
		if qualified {
			m := ensureModule(module)
			written, source = &m.Symbols, nil
			if moduleDocs := modules[module]; moduleDocs != nil {
				source = moduleDocs.Symbols
			}
		} else {
			name = fullName
		}
		symbol := docSymbol{Name: name, Kind: kind}
		if i := slices.IndexFunc(source, func(s docSymbol) bool { return s.Name == name && s.Kind == kind }); i >= 0 {
			symbol = source[i]
		}
		*written = append(*written, symbol)
		return &(*written)[len(*written)-1]
	}
	for name, constructor := range funcs.Map() {
		if strings.HasPrefix(name, "_") {
			continue // a lowered operator is not a written callee
		}
		symbol := add(name, "function")
		symbol.signatures = sync.OnceValue(func() []string { return nativeFunctionSignatures(name, constructor) })
	}
	for name, constructor := range vars.Map() {
		symbol := add(name, "var")
		symbol.variableType = sync.OnceValue(func() string { return constructor().Type().String() })
	}
	for _, asset := range coreDocumentationAssets() {
		name := path.Dir(asset)
		if name != "." {
			m := ensureModule(name)
			m.assets = append(m.assets, asset)
		}
	}
	for name := range embedded.ModuleNames {
		ensureModule(name).embedded = true
	}
	if types := ast.ResourceMetaType(); types != nil {
		for _, name := range types.Ord {
			field := docField{Name: name}
			if source := documentationField(asset.MetaFields, name); source != nil {
				field = *source
			}
			field.Type = types.Map[name].String()
			c.metaFields = append(c.metaFields, field)
		}
	}
	for _, kind := range engine.RegisteredResourcesNames() {
		resource := &docResource{Kind: kind}
		if i := slices.IndexFunc(asset.Resources, func(r *docResource) bool { return r.Kind == kind }); i >= 0 {
			resource = asset.Resources[i]
		}
		c.resources[kind] = resource
	}
	return c
})

func (c *docCatalog) module(name string) *docModule {
	m := c.modules[name]
	if m != nil {
		m.loaded.Do(m.loadEmbeddedDocumentation)
	}
	return m
}

func (c *docCatalog) symbol(module, name string, variable bool) *docSymbol {
	symbols := c.top
	if module != "" {
		m := c.module(module)
		if m == nil {
			return nil
		}
		symbols = m.Symbols
	}
	for i := range symbols {
		s := &symbols[i]
		if s.Name == name && (variable && s.Kind == "var" || !variable && s.Kind == "function") {
			return s
		}
	}
	return nil
}

func (m *docModule) loadEmbeddedDocumentation() {
	for _, asset := range m.assets {
		if data, err := core.Asset(asset); err == nil {
			m.addEmbeddedDeclarations(string(data), path.Join("lang/core", asset))
		}
	}
	if m.embedded {
		if fs, err := embedded.Lookup(m.ImportPath); err == nil {
			if data, err := fs.ReadFile("/" + interfaces.MetadataFilename); err == nil {
				if meta, err := interfaces.ParseMetadata(strings.NewReader(string(data))); err == nil {
					if data, err := fs.ReadFile("/" + meta.Main); err == nil {
						m.addEmbeddedDeclarations(string(data), m.ImportPath+"/"+meta.Main)
					}
				}
			}
		}
	}
	slices.SortFunc(m.Symbols, func(a, b docSymbol) int {
		if c := cmp.Compare(a.Name, b.Name); c != 0 {
			return c
		}
		return cmp.Compare(a.Kind, b.Kind)
	})
}

func (m *docModule) addEmbeddedDeclarations(text, source string) {
	program, err := parser.LexParse(io.MultiReader(strings.NewReader(text), strings.NewReader("\n")))
	if err != nil {
		return
	}
	for _, stmt := range program.(*ast.StmtProg).Body {
		var s docSymbol
		switch stmt := stmt.(type) {
		case *ast.StmtFunc:
			s.Name, s.Kind = stmt.Name, "function"
			s.signatures = sync.OnceValue(func() []string { return embeddedSignatures(stmt) })
		case *ast.StmtBind:
			s.Name, s.Kind = stmt.Ident, "var"
			if stmt.Type != nil {
				s.variableType = stmt.Type.String
			}
		case *ast.StmtClass:
			s.Name, s.Kind = stmt.Name, "class"
			if len(stmt.Args) > 0 {
				s.classContract = sync.OnceValue(func() []docClassParam {
					return newDocFile(text, program).classContract(stmt)
				})
			}
		default:
			continue
		}
		row, _ := stmt.(interfaces.PositionableNode).Pos()
		s.SourceFile, s.SourceLine = source, row+1
		if i := slices.IndexFunc(m.Symbols, func(old docSymbol) bool { return old.Name == s.Name && old.Kind == s.Kind }); i >= 0 {
			m.Symbols[i] = s
		} else {
			m.Symbols = append(m.Symbols, s)
		}
	}
}

func embeddedSignatures(stmt *ast.StmtFunc) []string {
	if stmt.Type != nil {
		return []string{stmt.Type.String()}
	}
	fn, ok := stmt.Func.(*ast.ExprFunc)
	if !ok {
		return nil
	}
	var b strings.Builder
	b.WriteString("func(")
	for i, arg := range fn.Args {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(arg.Name)
		if arg.Type != nil {
			b.WriteByte(' ')
			b.WriteString(arg.Type.String())
		}
	}
	b.WriteByte(')')
	if fn.Return != nil {
		b.WriteByte(' ')
		b.WriteString(fn.Return.String())
	}
	return []string{b.String()}
}

func (c *docCatalog) meta(name string) *docField {
	return documentationField(c.metaFields, name)
}

func (c *docCatalog) resource(name string) *docResource {
	r := c.resources[strings.ToLower(name)]
	if r != nil {
		r.loaded.Do(func() {
			fields, err := engineUtil.LangFieldNameToStructType(r.Kind)
			if err != nil {
				r.Fields = nil
				return
			}
			live := make([]docField, 0, len(fields))
			for name, typ := range fields {
				if !parser.IsResourceFieldIdentifier(name) {
					continue
				}
				field := docField{Name: name}
				if src := documentationField(r.Fields, name); src != nil {
					field = *src
				}
				field.Type = typ.String()
				live = append(live, field)
			}
			slices.SortFunc(live, func(a, b docField) int { return cmp.Compare(a.Name, b.Name) })
			r.Fields = live
		})
	}
	return r
}

func documentationField(fields []docField, name string) *docField {
	for i := range fields {
		if fields[i].Name == name {
			return &fields[i]
		}
	}
	return nil
}
