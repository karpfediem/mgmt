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
	"io"
	"slices"
	"strings"

	"github.com/purpleidea/mgmt/lang/analysis"
	"github.com/purpleidea/mgmt/lang/ast"
	"github.com/purpleidea/mgmt/lang/funcs"
	"github.com/purpleidea/mgmt/lang/interfaces"
	"github.com/purpleidea/mgmt/lang/parser"
	langUtil "github.com/purpleidea/mgmt/lang/util"
)

type docKind uint8

const (
	docMetaNamespace docKind = iota + 1
	docRelationship
	docEmbeddedImport
)

type docSpan struct{ start, end int }

func (s docSpan) contains(offset int) bool { return s.start <= offset && offset < s.end }
func (s docSpan) touches(offset int) bool  { return s.start <= offset && offset <= s.end && s.start < s.end }

// A documentation target is identified by its catalog entry, never by the
// spelling of an arbitrary identifier at the caret.
type docTarget struct {
	Module   *docModule
	Symbol   *docSymbol
	Resource *docResource
	Field    *docField
	docSpan
	kind    docKind
	written string
}

type docFile struct {
	text    string
	lines   []int
	program interfaces.Stmt
	scopes  []docScope
}

type docScope struct {
	docSpan
	program *ast.StmtProg
	class   *ast.StmtClass
	args    []*interfaces.Arg
}

func parseDocumentationSource(text string) (interfaces.Stmt, error) {
	input := strings.NewReader(text)
	if strings.HasSuffix(text, "\n") {
		return parser.LexParse(input)
	}
	return parser.LexParse(io.MultiReader(input, strings.NewReader("\n")))
}

func parseDocFile(text string, offset int) *docFile {
	program, err := parseDocumentationSource(text)
	if program == nil {
		// Prefer a recovered AST of the whole buffer: a valid declaration
		// after a broken statement can still shadow an earlier use.
		program = parser.LexParseEditorAST(text)
	}
	if program == nil {
		// Parse a complete prefix if a later malformed statement prevents
		// us from reaching the queried occurrence in the ordinary parser.
		if lexErr, ok := err.(*parser.LexParseErr); ok && lexErr.Row > 0 {
			end := 0
			for range lexErr.Row {
				i := strings.IndexByte(text[end:], '\n')
				if i < 0 {
					return nil
				}
				end += i + 1
			}
			if offset < end {
				program, _ = parseDocumentationSource(text[:end])
			}
		}
		if program == nil {
			return nil
		}
	}
	return newDocFile(text, program)
}

func newDocFile(text string, program interfaces.Stmt) *docFile {
	f := &docFile{text: text, program: program, lines: []int{0}}
	for i := 0; i < len(text); {
		j := strings.IndexByte(text[i:], '\n')
		if j < 0 {
			break
		}
		i += j + 1
		f.lines = append(f.lines, i)
	}
	return f
}

func (f *docFile) offset(row, col int) int {
	if row < 0 || row >= len(f.lines) || col < 0 {
		return -1
	}
	start, end := f.lines[row], len(f.text)
	if row+1 < len(f.lines) {
		end = f.lines[row+1] - 1
	}
	for i := range f.text[start:end] {
		if col == 0 {
			return start + i
		}
		col--
	}
	if col == 0 {
		return end
	}
	return -1
}

type docPosition interface {
	IsSet() bool
	Pos() (int, int)
	End() (int, int)
}

func (f *docFile) start(n docPosition) int {
	if !n.IsSet() {
		return -1
	}
	return f.offset(n.Pos())
}

func (f *docFile) span(n docPosition) docSpan {
	return docSpan{f.start(n), f.offset(n.End())}
}

func (f *docFile) trivia(start int) int {
	for start < len(f.text) {
		switch f.text[start] {
		case ' ', '\t', '\r', '\n':
			start++
		case '#':
			i := strings.IndexByte(f.text[start:], '\n')
			if i < 0 {
				return len(f.text)
			}
			start += i + 1
		default:
			return start
		}
	}
	return start
}

func docIdentifierByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_'
}

func (f *docFile) name(start int, name, separator string, fold bool) docSpan {
	if start < 0 || start >= len(f.text) || name == "" {
		return docSpan{}
	}
	at := start
	for {
		part, rest, more := name, "", false
		if separator != "" {
			part, rest, more = strings.Cut(name, separator)
		}
		end := at + len(part)
		if end > len(f.text) || end < len(f.text) && docIdentifierByte(f.text[end]) {
			return docSpan{}
		}
		word := f.text[at:end]
		if word != part && !(fold && strings.EqualFold(word, part)) {
			return docSpan{}
		}
		if !more {
			return docSpan{start, end}
		}
		dot := f.trivia(end)
		if !strings.HasPrefix(f.text[dot:], separator) {
			return docSpan{}
		}
		at, name = f.trivia(dot+len(separator)), rest
	}
}

func (f *docFile) variableName(start int, name string) docSpan {
	if start < 0 || start >= len(f.text) || f.text[start] != '$' {
		return docSpan{}
	}
	span := f.name(f.trivia(start+1), name, interfaces.ModuleSep, false)
	if span != (docSpan{}) {
		span.start = start
	}
	return span
}

func docTargetAt(text string, offset int, result *analysis.Result, filename string) docTarget {
	// A Go jump needs evidence from the whole document, even for
	// occurrences a partial editor AST could otherwise describe.
	program, _ := parseDocumentationSource(text)
	if program == nil {
		return docTarget{}
	}
	return newDocFile(text, program).targetAt(offset, result, filename, false)
}

func (f *docFile) targetAt(offset int, result *analysis.Result, filename string, allowSyntax bool) docTarget {
	var target docTarget
	var reference docReference
	_ = f.program.Apply(func(node interfaces.Node) error {
		switch node := node.(type) {
		case *ast.StmtImport:
			span := f.importPathSpan(node)
			if span.touches(offset) {
				if !allowSyntax {
					module := nativeCatalog().modules[node.Name]
					if module != nil && module.embedded {
						if info, _ := docImport(node); info != nil && info.IsSystem {
							// Registered embedded modules win before any workspace
							// lookup. Unrelated scope errors do not change that.
							target = docTarget{Module: module, docSpan: span, kind: docEmbeddedImport}
							break
						}
					}
				}
			} else {
				span = f.importAliasSpan(node, span, offset)
			}
			if span != (docSpan{}) && f.systemImport(node, result, filename, allowSyntax) {
				if module := nativeCatalog().module(node.Name); module != nil {
					target = docTarget{Module: module, docSpan: span, written: node.Alias}
				}
			}
		case *ast.ExprVar:
			if span := f.variableName(f.start(node), node.Name); span.touches(offset) {
				reference = docReference{name: node.Name, written: "$" + node.Name, variable: true, docSpan: span}
			}
		case *ast.ExprCall:
			if node.Var {
				break // a variable invocation is not a named registry function
			}
			written := node.Name
			var span docSpan
			if node.NameTextarea != nil {
				start := f.start(node.NameTextarea)
				span = f.name(start, written, interfaces.ModuleSep, false)
				if span == (docSpan{}) && node.Name == funcs.PanicDebugFuncName {
					written = funcs.PanicFuncName // lowering retains the written `panic`
					span = f.name(start, written, "", false)
				}
			}
			if span.touches(offset) {
				reference = docReference{name: node.Name, written: written, docSpan: span}
			}
		case *ast.StmtRes:
			start := f.start(node)
			if node.Collect && start >= 0 {
				start = f.trivia(start + len("collect"))
			}
			if span := f.name(start, node.Kind, interfaces.ClassSep, false); span.touches(offset) {
				if resource := nativeCatalog().resource(node.Kind); resource != nil {
					target = docTarget{Resource: resource, docSpan: span}
				}
				break
			}
			if !f.span(node).contains(offset) {
				break
			}
			for _, stmt := range node.Contents {
				if field, ok := stmt.(*ast.StmtResField); ok {
					span := f.name(f.start(field), field.Field, "", false)
					if span.touches(offset) {
						if resource := nativeCatalog().resource(node.Kind); resource != nil {
							if entry := documentationField(resource.Fields, field.Field); entry != nil {
								target = docTarget{Resource: resource, Field: entry, docSpan: span}
							}
						}
						break
					}
				}
			}
		case *ast.StmtEdgeHalf:
			if resource := nativeCatalog().resource(node.Kind); resource != nil {
				if span := f.name(f.start(node), node.Kind, interfaces.ClassSep, true); span.touches(offset) {
					target = docTarget{Resource: resource, docSpan: span, written: f.text[span.start:span.end]}
				} else if node.SendRecv != "" {
					end := f.offset(node.End())
					if span := f.name(end-len(node.SendRecv), node.SendRecv, "", false); span.touches(offset) {
						if field := documentationField(resource.Fields, node.SendRecv); field != nil {
							target = docTarget{Resource: resource, Field: field, docSpan: span}
						}
					}
				}
			}
		case *ast.StmtResMeta:
			if meta := f.metaTarget(node, offset); meta != (docTarget{}) {
				target = meta
			}
		case *ast.StmtResEdge:
			span := f.name(f.start(node), node.Property, "", false)
			if span.touches(offset) {
				for edge := range ast.ResourceEdgeFields {
					if strings.EqualFold(edge, node.Property) {
						target = docTarget{kind: docRelationship, docSpan: span, written: node.Property}
						break
					}
				}
			}
		}
		return nil
	})
	if target != (docTarget{}) || reference.name == "" {
		return target
	}
	if result != nil {
		// Query at the AST name, including when a cursor sits at its end.
		if binding, ok := result.Lookup(filename, reference.start); ok {
			if binding.Registry == "" || !allowSyntax && binding.Embedded {
				return docTarget{}
			}
			module, member, qualified := strings.Cut(binding.Registry, interfaces.ModuleSep)
			if !qualified {
				module, member = "", module
			}
			target := docTarget{Module: nativeCatalog().module(module), Symbol: nativeCatalog().symbol(module, member, reference.variable)}
			return f.referenceTarget(target, reference, offset)
		}
	}
	if allowSyntax {
		return f.resolveCatalogReference(reference, offset, result, filename)
	}
	return docTarget{}
}

func (f *docFile) systemImport(node *ast.StmtImport, checked *analysis.Result, filename string, allowSyntax bool) bool {
	if checked != nil {
		name, ok := checked.SystemImportAt(filename, f.start(node))
		return ok && name == node.Name
	}
	// Without a scoped result only plain system names are unambiguous.
	// Slash imports can instead be project modules. Navigation never
	// uses this fallback.
	if !allowSyntax || strings.ContainsRune(node.Name, '/') {
		return false
	}
	info, _ := docImport(node)
	return info != nil && info.IsSystem
}

func (f *docFile) importPathSpan(imp *ast.StmtImport) docSpan {
	start := f.start(imp)
	if start < 0 {
		return docSpan{}
	}
	quote := f.trivia(start + len("import"))
	if quote >= len(f.text) || f.text[quote] != '"' {
		return docSpan{}
	}
	end := quote + 1
	for end < len(f.text) && f.text[end] != '"' {
		if f.text[end] == '\\' {
			end++
		}
		end++
	}
	if end >= len(f.text) {
		return docSpan{}
	}
	return docSpan{quote + 1, end}
}

func (f *docFile) importAliasSpan(imp *ast.StmtImport, span docSpan, offset int) docSpan {
	if span == (docSpan{}) || imp.Alias == "" {
		return docSpan{}
	}
	as := f.trivia(span.end + 1)
	if !strings.HasPrefix(f.text[as:], "as") {
		return docSpan{}
	}
	if span := f.name(f.trivia(as+2), imp.Alias, "", false); span.touches(offset) {
		return span
	}
	return docSpan{}
}

func (f *docFile) metaTarget(node *ast.StmtResMeta, offset int) docTarget {
	namespace := f.name(f.start(node), ast.MetaField, "", true)
	if namespace == (docSpan{}) {
		return docTarget{}
	}
	colon := f.trivia(namespace.end)
	if colon >= len(f.text) || f.text[colon] != ':' {
		if namespace.contains(offset) {
			return docTarget{kind: docMetaNamespace, docSpan: namespace}
		}
		return docTarget{}
	}
	field := nativeCatalog().meta(strings.ToLower(node.Property))
	if field == nil {
		return docTarget{}
	}
	key := f.name(f.trivia(colon+1), node.Property, "", false)
	if key.contains(offset) {
		return docTarget{Field: field, docSpan: key}
	}
	if namespace.contains(offset) {
		return docTarget{Field: field, docSpan: namespace}
	}
	return docTarget{}
}

type docReference struct {
	docSpan
	name, written string
	variable      bool
}

func (f *docFile) resolveCatalogReference(ref docReference, offset int, checked *analysis.Result, filename string) docTarget {
	alias, member, qualified := strings.Cut(ref.name, interfaces.ModuleSep)
	var target docTarget
	f.eachScopeAt(ref.start, func(scope docScope) bool {
		for _, arg := range scope.args {
			if ref.variable && arg.Name == ref.name {
				return false
			}
		}
		if scope.program == nil {
			return true
		}
		var namedImport bool
		for _, stmt := range scope.program.Body {
			switch stmt := stmt.(type) {
			case *ast.StmtBind:
				if ref.variable && stmt.Ident == ref.name {
					target = docTarget{}
					return false
				}
			case *ast.StmtFunc:
				if !ref.variable && stmt.Name == ref.name {
					target = docTarget{}
					return false
				}
			case *ast.StmtInclude:
				if qualified && stmt.Alias == alias {
					target = docTarget{}
					return false
				}
			case *ast.StmtImport:
				info, effectiveAlias := docImport(stmt)
				if info == nil {
					continue
				}
				name := ref.name
				if qualified && effectiveAlias == alias {
					if namedImport || !f.systemImport(stmt, checked, filename, true) {
						target = docTarget{}
						return false
					}
					namedImport, name = true, member
				} else if effectiveAlias != interfaces.BareSymbol {
					continue
				} else if !f.systemImport(stmt, checked, filename, true) {
					// A project bare import can re-export names; without a
					// unique binding do not assign it an unrelated builtin.
					target = docTarget{}
					return false
				}
				if sym := nativeCatalog().symbol(stmt.Name, name, ref.variable); sym != nil {
					if target.Symbol != nil {
						target = docTarget{}
						return false
					}
					target = docTarget{Module: nativeCatalog().module(stmt.Name), Symbol: sym}
				}
			}
		}
		return target.Symbol == nil
	}, func() {
		if !qualified {
			target.Symbol = nativeCatalog().symbol("", ref.name, ref.variable)
		}
	})
	return f.referenceTarget(target, ref, offset)
}

func (f *docFile) referenceTarget(target docTarget, ref docReference, offset int) docTarget {
	if target.Symbol == nil {
		return docTarget{}
	}
	alias, _, qualified := strings.Cut(ref.name, interfaces.ModuleSep)
	if !qualified {
		target.docSpan, target.written = ref.docSpan, ref.written
		return target
	}
	start := ref.start
	if ref.variable {
		start = f.trivia(start + 1)
	}
	namespace := docSpan{start, start + len(alias)}
	if target.Module != nil && (namespace.touches(offset) || ref.start == offset && ref.variable) {
		target.Symbol, target.docSpan = nil, namespace
		return target
	}
	dot := f.trivia(namespace.end)
	span := (docSpan{f.trivia(dot + 1), ref.end})
	if span.touches(offset) {
		target.docSpan, target.written = span, ref.written
		return target
	}
	return docTarget{}
}

func docImport(stmt *ast.StmtImport) (*interfaces.ImportData, string) {
	info, err := langUtil.ParseImportName(stmt.Name)
	if err != nil {
		return nil, ""
	}
	alias := stmt.Alias
	if alias == "" {
		alias = info.Alias
	}
	return info, alias
}

func workspaceModuleCard(format, alias string, info *interfaces.ImportData, path, text string) *hoverCard {
	module := docModule{ImportPath: info.Name, DefaultNamespace: info.Alias}
	program, _ := parseDocumentationSource(text)
	if program == nil {
		program = parser.LexParseEditorAST(text)
	}
	if prog, ok := program.(*ast.StmtProg); ok {
		for _, stmt := range prog.Body {
			if symbol := docDeclarationSymbol(stmt); symbol.Name != "" {
				module.Symbols = append(module.Symbols, symbol)
			}
		}
		sortDocSymbols(module.Symbols)
		module.Symbols = slices.CompactFunc(module.Symbols, func(a, b docSymbol) bool {
			return a.Name == b.Name && a.Kind == b.Kind
		})
	}
	return module.card(format, "Module", alias, moduleSourceSummary(text), path)
}

// Use the first descriptive comment block in the source header. A license
// header is not a module description, and comments after code are not global.
func moduleSourceSummary(text string) string {
	var block strings.Builder
	var boilerplate bool
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSpace(line)
		if body, ok := strings.CutPrefix(line, "#"); ok {
			body = strings.TrimSpace(body)
			lower := strings.ToLower(body)
			boilerplate = boilerplate || strings.Contains(lower, "copyright") || strings.Contains(lower, "spdx-")
			block.WriteString(body)
			block.WriteByte('\n')
			continue
		}
		if summary := strings.TrimSpace(block.String()); summary != "" && !boilerplate {
			return summary
		}
		if line != "" {
			return ""
		}
		block.Reset()
		boilerplate = false
	}
	if !boilerplate {
		return strings.TrimSpace(block.String())
	}
	return ""
}

// eachScopeAt visits source scopes from the innermost toward the file scope.
// This also works for an uninstantiated class body, which the compiler has
// deliberately not scoped yet.
func (f *docFile) eachScopeAt(offset int, visit func(docScope) bool, exhausted func()) {
	if f.scopes == nil {
		frames := make(map[docSpan]docScope)
		root := f.program.(*ast.StmtProg)
		fileSpan := docSpan{0, len(f.text) + 1}
		frames[fileSpan] = docScope{docSpan: fileSpan, program: root}
		for frame := range parser.EditorScopes(root) {
			span := f.span(frame.Body)
			if span.start < 0 || span.end <= span.start {
				continue
			}
			scope := frames[span]
			scope.docSpan = span
			if frame.Program != nil {
				scope.program = frame.Program
			}
			if frame.Args != nil {
				scope.args, scope.class = frame.Args, frame.Class
			}
			frames[span] = scope
		}
		f.scopes = make([]docScope, 0, len(frames))
		for _, frame := range frames {
			f.scopes = append(f.scopes, frame)
		}
		slices.SortFunc(f.scopes, func(a, b docScope) int {
			return (a.end - a.start) - (b.end - b.start)
		})
	}
	for _, scope := range f.scopes {
		if scope.contains(offset) && !visit(scope) {
			return
		}
	}
	if exhausted != nil {
		exhausted()
	}
}
