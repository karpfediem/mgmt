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
	"slices"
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

type docImportClasses func(*interfaces.ImportData) analysis.CompletionImportExports

type hoverDocumentation struct {
	format        string
	importClasses docImportClasses
	untitledURI   string
}

func (d hoverDocumentation) hover(text string, offset int, checked *analysis.Result, filename string, ref analysis.Reference) any {
	format := d.format
	if format == "" {
		format = hoverMarkdown
	}
	canHaveClass := strings.Contains(text, "class") || strings.Contains(text, "include")
	if ref.Declaration.Path == "" || canHaveClass {
		if file := parseDocFile(text, offset); file != nil {
			target := file.targetAt(offset, checked, filename, true)
			if card := target.card(format); card != nil {
				return card.result(text, target.docSpan)
			}
			if canHaveClass {
				source := filename
				if d.untitledURI != "" {
					source = d.untitledURI
				}
				card, span := file.classHover(offset, checked, filename, source, format, ref, d.importClasses)
				if span != (docSpan{}) {
					if card != nil {
						return card.result(text, span)
					}
					return nil // don't substitute another kind of documentation for an unresolved include
				}
			}
		}
	}
	if ref.Type != "" {
		return hover{Contents: markupContent{Kind: format, Value: ref.Type}}
	}
	return nil
}

func (f *docFile) classHover(offset int, checked *analysis.Result, filename, source, format string, ref analysis.Reference, importClasses docImportClasses) (*hoverCard, docSpan) {
	var declaration *ast.StmtClass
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
			if node.NameTextarea != nil {
				if at := f.span(node.NameTextarea); at.touches(offset) {
					declaration, span = node, at
					break
				}
			}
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
	if declaration != nil {
		card := f.classCard(declaration, declaration.Name, source, format)
		for _, param := range f.classContract(declaration) {
			if len(param.fields) > 0 {
				card.inferredFields(" for $"+param.arg.Name, param.fields)
			}
		}
		return card, span
	}
	if include {
		if checked != nil {
			// A known occurrence with no unique declaration isn't an invitation
			// to guess a binding. Only use syntax if this include wasn't scoped.
			if binding, found := checked.Lookup(filename, span.start); found {
				if binding.Embedded && binding.Registry != "" {
					module, member, _ := strings.Cut(binding.Registry, interfaces.ModuleSep)
					return nativeCatalog().module(module).member(member, "class", name).card(format), span
				}
				if binding.Declaration.Path == filename {
					return f.classIncludeAt(binding.Declaration.Start, name, source, format), span
				}
				if text, ok := checked.Source(binding.Declaration.Path); ok {
					return importedClassCard(text, binding.Declaration, name, format), span
				}
				return nil, span
			}
		}
		return f.uncheckedIncludeCard(name, span.start, source, format, importClasses), span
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

// Resolve an unscoped include, e.g. in an uninstantiated class or after an
// unrelated error. Only read an imported declaration from the guarded compiler
// snapshot, and never fall through a potentially shadowing binding.
func (f *docFile) uncheckedIncludeCard(name string, offset int, filename, format string, importClasses docImportClasses) *hoverCard {
	var local *ast.StmtClass
	var imported analysis.CompletionClassDeclaration
	var embedded docTarget
	alias, member, qualified := strings.Cut(name, interfaces.ModuleSep)
	f.eachScopeAt(offset, func(scope docScope) bool {
		if scope.program == nil {
			return true
		}
		var direct *ast.StmtClass
		for _, stmt := range scope.program.Body {
			switch stmt := stmt.(type) {
			case *ast.StmtClass:
				if stmt.Name == name {
					if direct != nil {
						return false
					}
					direct = stmt
				}
			case *ast.StmtInclude:
				if qualified && stmt.Alias == alias {
					return false // the alias depends on a scoped include instance
				}
			}
		}
		if direct != nil {
			local = direct // a local declaration takes precedence over a bare import
			return false
		}
		var namedImport, found bool
		var declaration analysis.CompletionClassDeclaration
		var target docTarget
		for _, stmt := range scope.program.Body {
			stmt, ok := stmt.(*ast.StmtImport)
			if !ok {
				continue
			}
			info, importedAlias := docImport(stmt)
			if info == nil {
				importedAlias = stmt.Alias
			}
			targetName := name
			if qualified && importedAlias == alias {
				if namedImport {
					return false // duplicate import aliases are invalid in this scope
				}
				namedImport, targetName = true, member
			} else if importedAlias != interfaces.BareSymbol {
				continue
			}
			if info == nil || importClasses == nil {
				return false
			}
			exports := importClasses(info)
			if !exports.Resolved {
				return false
			}
			candidate, hasSource := exports.ClassDeclarations[targetName]
			if !hasSource && !slices.Contains(exports.Classes, targetName) {
				continue // the outer scope can still supply this particular member
			}
			if found {
				return false
			}
			found = true
			declaration = candidate
			if declaration.Span.Path == "" && info.IsSystem {
				target = nativeCatalog().module(info.Name).member(targetName, "class", name)
			}
		}
		if found {
			imported, embedded = declaration, target
		}
		return !found
	}, nil)
	if local != nil {
		return f.classIncludeCard(local, name, filename, format)
	}
	if imported.Span.Path != "" {
		return importedClassCard(imported.Text, imported.Span, name, format)
	}
	return embedded.card(format)
}

func importedClassCard(text string, declaration analysis.Span, name, format string) *hoverCard {
	if file := parseDocFile(text, declaration.Start); file != nil {
		return file.classIncludeAt(declaration.Start, name, declaration.Path, format)
	}
	return nil
}

func (f *docFile) classIncludeAt(offset int, name, filename, format string) *hoverCard {
	if class := f.classAtDeclaration(offset); class != nil {
		return f.classIncludeCard(class, name, filename, format)
	}
	return nil
}

func (f *docFile) classIncludeCard(class *ast.StmtClass, name, filename, format string) *hoverCard {
	if card := f.includeCard(class, name, format); card != nil {
		return card
	}
	return f.classCard(class, name, filename, format)
}

func (f *docFile) classCard(class *ast.StmtClass, name, filename, format string) *hoverCard {
	card := newHoverCard(format, "class "+name+f.classParameters(class), f.classSummary(class))
	card.metadata("Kind", "Class", false)
	row, _ := class.Pos()
	card.source(filename, row+1)
	return card
}

// Use the original parameter spelling, not inferred argument or call types.
func (f *docFile) classParameters(class *ast.StmtClass) string {
	end := f.start(class.Body.(*ast.StmtProg))
	if start := f.span(class.NameTextarea).end; start >= 0 && end >= start {
		return strings.TrimSpace(f.text[start:end])
	}
	return ""
}

func (f *docFile) classSummary(class *ast.StmtClass) string {
	row, _ := class.Pos()
	if row > 0 && strings.TrimSpace(f.text[f.lines[row]:f.start(class)]) == "" {
		first := row
		for first > 0 {
			line := strings.TrimSpace(f.text[f.lines[first-1]:f.lines[first]])
			if !strings.HasPrefix(line, "#") {
				break
			}
			first--
		}
		var summary strings.Builder
		for i := first; i < row; i++ {
			line := strings.TrimLeft(f.text[f.lines[i]:f.lines[i+1]], " \t")
			line = strings.TrimPrefix(strings.TrimRight(line, "\r\n"), "#")
			if i > first {
				summary.WriteByte('\n')
			}
			summary.WriteString(strings.TrimPrefix(line, " "))
		}
		if text := strings.TrimSpace(summary.String()); text != "" {
			return text
		}
	}
	// A comment immediately after the opening brace documents the class
	// header, but a comment after a body statement belongs to that statement.
	if start := f.start(class.Body.(*ast.StmtProg)); start >= 0 && start < len(f.text) {
		line, _, _ := strings.Cut(f.text[start+1:], "\n")
		if comment, ok := strings.CutPrefix(strings.TrimSpace(line), "#"); ok {
			return strings.TrimSpace(comment)
		}
	}
	return ""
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
