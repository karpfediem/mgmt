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
	"strings"

	"github.com/purpleidea/mgmt/lang/analysis"
	"github.com/purpleidea/mgmt/lang/ast"
	"github.com/purpleidea/mgmt/lang/funcs"
	"github.com/purpleidea/mgmt/lang/interfaces"
	"github.com/purpleidea/mgmt/lang/types"
)

type docContractField struct {
	name, typ string
	optional  bool
}

type docClassParam struct {
	arg    *interfaces.Arg
	fields []docContractField
}

type docImportClass func(*interfaces.ImportData, string) (analysis.CompletionClassDeclaration, bool)

type hoverDocumentation struct {
	format      string
	importClass docImportClass
}

func (d hoverDocumentation) hover(text string, offset int, checked *analysis.Result, filename string, ref analysis.Reference) any {
	format := d.format
	if format == "" {
		format = hoverMarkdown
	}
	canHaveContract := strings.Contains(text, "class") || strings.Contains(text, "include")
	if ref.Declaration.Path == "" || canHaveContract {
		if file := parseDocFile(text, offset); file != nil {
			target := file.targetAt(offset, checked, filename, true)
			if card := target.card(format); card != nil {
				return card.result(text, target.docSpan)
			}
			if canHaveContract {
				if card, span := file.classHover(offset, checked, filename, format, ref, d.importClass); card != nil {
					return card.result(text, span)
				}
			}
		}
	}
	if ref.Type != "" {
		return hover{Contents: markupContent{Kind: format, Value: ref.Type}}
	}
	return nil
}

func (f *docFile) classHover(offset int, checked *analysis.Result, filename, format string, ref analysis.Reference, importClass docImportClass) (*hoverCard, docSpan) {
	var fieldClass *ast.StmtClass
	var fieldArg *interfaces.Arg
	var name string
	var span docSpan
	var include bool
	_ = f.program.Apply(func(node interfaces.Node) error {
		switch node := node.(type) {
		case *ast.StmtInclude:
			if node.NameTextarea == nil {
				break
			}
			if at := f.span(node.NameTextarea); at.touches(offset) {
				include, span, name = true, at, node.Name
			}
		case *ast.StmtClass:
			for _, arg := range node.Args {
				if at := f.variableName(f.start(arg), arg.Name); at.touches(offset) {
					fieldClass, fieldArg, span = node, arg, at
					break
				}
			}
		case *ast.ExprVar:
			if at := f.variableName(f.start(node), node.Name); at.touches(offset) {
				name, span = node.Name, at
			}
		}
		return nil
	})
	if include {
		if ref.Declaration.Path == "" && checked != nil {
			ref, _ = checked.Lookup(filename, span.start)
		}
		if ref.Embedded && ref.Registry != "" {
			module, member, _ := strings.Cut(ref.Registry, interfaces.ModuleSep)
			target := nativeCatalog().module(module).member(member, "class", name)
			return target.card(format), span
		}
		sourceFile, class := f, (*ast.StmtClass)(nil)
		if ref.Declaration.Path != "" {
			if ref.Declaration.Path != filename {
				text, ok := checked.Source(ref.Declaration.Path)
				if !ok {
					return nil, docSpan{}
				}
				sourceFile = parseDocFile(text, ref.Declaration.Start)
			}
			if sourceFile != nil {
				class = sourceFile.classAtDeclaration(ref.Declaration.Start)
			}
		} else {
			sourceFile, class = f.uncheckedIncludeClass(name, span.start, importClass)
		}
		if class == nil {
			return nil, docSpan{}
		}
		return sourceFile.includeCard(class, name, format), span
	}
	if fieldArg == nil && name != "" {
		fieldClass, fieldArg = f.classParameterAt(name, span.start)
		if fieldArg != nil && ref.Declaration.Path != "" {
			param := f.variableName(f.start(fieldArg), fieldArg.Name)
			if ref.Declaration.Path != filename || !param.contains(ref.Declaration.Start) {
				return nil, docSpan{}
			}
		}
	}
	if fieldArg != nil {
		for _, param := range f.classContract(fieldClass) {
			if param.arg == fieldArg && len(param.fields) > 0 {
				return classParamCard(format, fieldClass.Name, param), span
			}
		}
	}
	return nil, docSpan{}
}

func (f *docFile) classAtDeclaration(offset int) *ast.StmtClass {
	var result *ast.StmtClass
	_ = f.program.Apply(func(node interfaces.Node) error {
		if class, ok := node.(*ast.StmtClass); ok && class.NameTextarea != nil && f.span(class.NameTextarea).contains(offset) {
			result = class
		}
		return nil
	})
	return result
}

// Resolve a contract even if the arguments prevented a fully scoped program.
// The fallback uses the native import compiler and its guarded class source,
// never a filename or declaration guessed from the written qualifier.
func (f *docFile) uncheckedIncludeClass(name string, offset int, importClass docImportClass) (*docFile, *ast.StmtClass) {
	var file *docFile
	var class *ast.StmtClass
	alias, member, qualified := strings.Cut(name, interfaces.ModuleSep)
	f.eachScopeAt(offset, func(scope docScope) bool {
		if scope.program == nil {
			return true
		}
		for _, stmt := range scope.program.Body {
			var source *docFile
			var candidate *ast.StmtClass
			switch stmt := stmt.(type) {
			case *ast.StmtClass:
				if stmt.Name == name {
					source, candidate = f, stmt
				}
			case *ast.StmtInclude:
				if qualified && stmt.Alias == alias {
					// This alias depends on a scoped include instance.
					file, class = nil, nil
					return false
				}
			case *ast.StmtImport:
				info, importedAlias := docImport(stmt)
				if info == nil || importedAlias != interfaces.BareSymbol && !(qualified && importedAlias == alias) {
					continue
				}
				if importClass == nil {
					file, class = nil, nil
					return false
				}
				targetName := member
				if importedAlias == interfaces.BareSymbol {
					targetName = name
				}
				if declaration, ok := importClass(info, targetName); ok {
					source = parseDocFile(declaration.Text, declaration.Span.Start)
					if source != nil {
						candidate = source.classAtDeclaration(declaration.Span.Start)
					}
				}
			}
			if candidate != nil {
				if class != nil {
					file, class = nil, nil
					return false
				}
				file, class = source, candidate
			}
		}
		return class == nil
	}, nil)
	return file, class
}

func (f *docFile) classParameterAt(name string, offset int) (*ast.StmtClass, *interfaces.Arg) {
	var class *ast.StmtClass
	var param *interfaces.Arg
	f.eachScopeAt(offset, func(scope docScope) bool {
		if scope.program != nil {
			for _, stmt := range scope.program.Body {
				if bind, ok := stmt.(*ast.StmtBind); ok && bind.Ident == name {
					return false
				}
			}
		}
		for _, arg := range scope.args {
			if arg.Name == name {
				class, param = scope.class, arg
				return false
			}
		}
		return true
	}, nil)
	if class == nil {
		return nil, nil
	}
	return class, param
}

func (f *docFile) classContract(class *ast.StmtClass) []docClassParam {
	if len(class.Args) == 0 {
		return nil
	}
	params := make([]docClassParam, len(class.Args))
	indexes := make(map[*interfaces.Arg]int, len(class.Args))
	for i, arg := range class.Args {
		params[i].arg = arg
		indexes[arg] = i
		if arg.Type != nil && arg.Type.Kind == types.KindStruct {
			for _, field := range arg.Type.Ord {
				params[i].fields = append(params[i].fields, docContractField{name: field, typ: arg.Type.Map[field].String()})
			}
		}
	}
	add := func(expr interfaces.Expr, typ *types.Type) {
		variable, name, optional := docProjection(expr)
		if variable == nil || strings.Contains(variable.Name, interfaces.ModuleSep) {
			return
		}
		owner, arg := f.classParameterAt(variable.Name, f.start(variable))
		if owner != class {
			return
		}
		param := &params[indexes[arg]]
		for i := range param.fields {
			field := &param.fields[i]
			if field.name == name {
				field.optional = field.optional && optional
				if field.typ == "" && typ != nil {
					field.typ = typ.String()
				}
				return
			}
		}
		param.fields = append(param.fields, docContractField{name: name, typ: completionType(typ, ""), optional: optional})
	}
	_ = class.Body.Apply(func(node interfaces.Node) error {
		switch node := node.(type) {
		case *ast.ExprCall:
			if node.Name == funcs.StructLookupFuncName || node.Name == funcs.StructLookupOptionalFuncName {
				add(node, nil)
			}
		case *ast.StmtBind:
			if node.Type != nil {
				add(node.Value, node.Type)
			}
		}
		return nil
	})
	return params
}

func docProjection(expr interfaces.Expr) (*ast.ExprVar, string, bool) {
	expr = unwrapDocProjection(expr)
	switch expr := expr.(type) {
	case *ast.ExprExcept:
		return docProjection(expr.Expr)
	case *ast.ExprCall:
		if expr.NameTextarea != nil || len(expr.Args) < 2 {
			break
		}
		if expr.Name == funcs.StructLookupFuncName || expr.Name == funcs.StructLookupOptionalFuncName {
			variable, _ := unwrapDocProjection(expr.Args[0]).(*ast.ExprVar)
			if name, ok := expr.Args[1].(*ast.ExprStr); ok {
				return variable, name.V, expr.Name == funcs.StructLookupOptionalFuncName
			}
		} else if operator, ok := expr.Args[0].(*ast.ExprStr); ok && operator.V == "or" {
			return docProjection(expr.Args[1])
		}
	}
	return nil, "", false
}

func unwrapDocProjection(expr interfaces.Expr) interfaces.Expr {
	switch x := expr.(type) {
	case *ast.ExprParen:
		return unwrapDocProjection(x.Inner)
	case *ast.ExprBlock:
		return unwrapDocProjection(x.Inner)
	default:
		return expr
	}
}

func classParamCard(format, name string, param docClassParam) *hoverCard {
	card := newHoverCard(format, "$"+param.arg.Name, "Used as a struct with these inferred fields:")
	card.metadata("Kind", "Class parameter", false)
	card.metadata("Class", name, true)
	card.inferredFields("", param.fields)
	return card
}

func (f *docFile) includeCard(class *ast.StmtClass, name, format string) *hoverCard {
	return includeContractCard(f.classContract(class), name, format)
}

func includeContractCard(params []docClassParam, name, format string) *hoverCard {
	var card *hoverCard
	for _, param := range params {
		if len(param.fields) == 0 {
			continue
		}
		if card == nil {
			card = newHoverCard(format, "include "+name, "Struct fields inferred from the class body.")
			card.metadata("Kind", "Include contract", false)
		}
		card.inferredFields(" for $"+param.arg.Name, param.fields)
	}
	return card
}

func (c *hoverCard) inferredFields(suffix string, fields []docContractField) {
	add := func(label string, optional bool) {
		labeled := false
		for _, field := range fields {
			if field.optional != optional {
				continue
			}
			if !labeled {
				c.label(label+suffix, false)
				labeled = true
			}
			c.entry(field.name, field.typ)
		}
	}
	add("Required fields", false)
	add("Optional fields", true)
}
