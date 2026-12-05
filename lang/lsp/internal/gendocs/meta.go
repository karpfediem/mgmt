// SPDX-License-Identifier: GPL-3.0-only
// Copyright (C) karpfen
// Ported from mcl-lsp/internal/mgmtcatalog/meta.go.

package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

func collectMetaDocs(root string) ([]ResourceField, error) {
	const checkerPath = "lang/ast/structs.go"
	fset := token.NewFileSet()
	checker, err := parseDocFile(fset, filepath.Join(root, checkerPath))
	if err != nil {
		return nil, err
	}

	// The engine declarations provide prose and anchors. Their field names
	// and Go types do not define the compiler's MCL meta schema.
	fieldByTrait := metaOutputTraits(checker)
	files, err := filepath.Glob(filepath.Join(root, "engine", "*.go"))
	if err != nil {
		return nil, err
	}
	var fields []ResourceField
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parseDocFile(fset, path)
		if err != nil {
			return nil, err
		}
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.TYPE {
				continue
			}
			for _, spec := range gen.Specs {
				typ := spec.(*ast.TypeSpec)
				if typ.Name.Name == "MetaParams" {
					strct := typ.Type.(*ast.StructType)
					for _, field := range strct.Fields.List {
						for _, name := range field.Names {
							fields = append(fields, metaDoc(root, fset, name.Pos(), strings.ToLower(name.Name), field.Doc, field.Comment))
						}
					}
				}
				if name := fieldByTrait[typ.Name.Name]; name != "" {
					fields = append(fields, metaDoc(root, fset, typ.Pos(), name, typ.Doc, gen.Doc))
				}
			}
		}
	}
	sort.Slice(fields, func(i, j int) bool { return fields[i].Name < fields[j].Name })
	return fields, nil
}

func parseDocFile(fset *token.FileSet, path string) (*ast.File, error) {
	return parser.ParseFile(fset, path, nil, parser.ParseComments|parser.SkipObjectResolution)
}

func metaDoc(root string, fset *token.FileSet, pos token.Pos, name string, doc, fallback *ast.CommentGroup) ResourceField {
	p := fset.Position(pos)
	summary := cleanCommentGroup(doc)
	if summary == "" {
		summary = cleanCommentGroup(fallback)
	}
	return ResourceField{Name: name, SourceFile: toPosix(root, p.Filename), SourceLine: p.Line, Summary: summary}
}

// metaOutputTraits associates meta property spellings with the optional engine
// interfaces that supply their docs.
func metaOutputTraits(checker *ast.File) map[string]string {
	var output *ast.FuncDecl
	for _, decl := range checker.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if ok && fn.Name.Name == "Output" && fn.Recv != nil && receiverTypeName(fn.Recv.List[0].Type) == "StmtRes" {
			output = fn
			break
		}
	}
	if output == nil {
		return nil
	}
	fieldByTrait := make(map[string]string)
	ast.Inspect(output.Body, func(node ast.Node) bool {
		clause, ok := node.(*ast.CaseClause)
		if !ok {
			return true
		}
		for _, label := range clause.List {
			literal, ok := label.(*ast.BasicLit)
			if !ok || literal.Kind != token.STRING {
				continue
			}
			name, _ := strconv.Unquote(literal.Value)
			for _, body := range clause.Body {
				ast.Inspect(body, func(node ast.Node) bool {
					assertion, ok := node.(*ast.TypeAssertExpr)
					if !ok {
						return true
					}
					if sel, ok := assertion.Type.(*ast.SelectorExpr); ok {
						if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "engine" {
							fieldByTrait[sel.Sel.Name] = name
						}
					}
					return false
				})
			}
		}
		return true
	})
	return fieldByTrait
}
