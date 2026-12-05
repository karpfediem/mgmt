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
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/purpleidea/mgmt/engine"
	"github.com/purpleidea/mgmt/lang"
	"github.com/purpleidea/mgmt/lang/ast"
	"github.com/purpleidea/mgmt/lang/interfaces"
	"github.com/purpleidea/mgmt/lang/parser"
	"github.com/purpleidea/mgmt/lang/types"
)

const (
	completionFunction = 3
	completionVariable = 6
	completionClass    = 7
	completionModule   = 9
	completionProperty = 10
	completionKeyword  = 14
	completionFile     = 17
	completionFolder   = 19
)

type completionItem struct {
	Label         string         `json:"label"`
	Kind          int            `json:"kind"`
	Detail        string         `json:"detail,omitempty"`
	Documentation *markupContent `json:"documentation,omitempty"`
	FilterText    string         `json:"filterText"`
	TextEdit      textEdit       `json:"textEdit"`
}

func (s *server) completionRequest(ctx context.Context, id, params json.RawMessage) error {
	var p struct {
		TextDocument struct {
			URI string `json:"uri"`
		} `json:"textDocument"`
		Position struct {
			Line      *int `json:"line"`
			Character *int `json:"character"`
		} `json:"position"`
	}
	if err := json.Unmarshal(params, &p); err != nil || p.TextDocument.URI == "" ||
		p.Position.Line == nil || p.Position.Character == nil || *p.Position.Line < 0 || *p.Position.Character < 0 {
		return s.fail(id, codeInvalidParams, "Invalid params")
	}
	items := s.complete(ctx, p.TextDocument.URI, position{*p.Position.Line, *p.Position.Character})
	return writeFrame(s.out, response{JSONRPC: jsonRPCVersion, ID: id, Result: items})
}

func (s *server) complete(ctx context.Context, uri string, pos position) []completionItem {
	out := completionItems{items: []completionItem{}, format: s.completionDocumentationFormat}
	workspace := completionWorkspace{ctx: ctx, server: s, entry: documentPath(uri)}
	defer workspace.close()
	doc, open := s.documents[uri]
	text := doc.text
	if !open {
		if !workspace.open() {
			return out.items
		}
		saved := workspace.graph.read(workspace.entry)
		if saved == nil {
			return out.items
		}
		text = saved.text
	}
	offset, ok := offsetAt(text, pos)
	if !ok || ctx.Err() != nil {
		return out.items
	}
	c := parser.CompletionAt(text, offset)
	start := advancePosition(text, 0, c.Start, position{})
	end := advancePosition(text, c.Start, c.End, start)
	if start.Line != end.Line {
		return out.items // an LSP CompletionItem edit is single-line
	}
	out.context, out.span = c, sourceRange{Start: start, End: end}
	switch {
	case c.Import:
		workspace.importPaths(&out)
	case c.MetaProperty:
		out.resourceMetaProperties()
	case c.FieldKind != "":
		out.resourceFields()
	default:
		for _, word := range c.Words {
			out.add(word, word, word, completionKeyword, "")
		}
		if c.ResourceKind {
			out.resourceKinds()
		}
		if c.Variables || c.Functions || c.Classes {
			workspace.visibleNames(&out, text)
		}
	}
	slices.SortFunc(out.items, func(a, b completionItem) int {
		if order := strings.Compare(a.FilterText, b.FilterText); order != 0 {
			return order
		}
		return a.Kind - b.Kind
	})
	return out.items
}

type completionItems struct {
	context parser.CompletionContext
	format  string
	span    sourceRange
	seen    map[completionKey]bool
	items   []completionItem
}

type completionKey struct {
	label string
	kind  int
}

func (o *completionItems) add(label, filter, replacement string, kind int, detail string, docs ...docTarget) bool {
	if !strings.HasPrefix(filter, o.context.Prefix) {
		return false
	}
	key := completionKey{label, kind}
	if o.seen[key] {
		return false
	}
	if o.seen == nil {
		o.seen = make(map[completionKey]bool)
	}
	o.seen[key] = true
	var documentation *markupContent
	if len(docs) > 0 {
		if card := docs[0].card(o.format); card != nil {
			markup := card.markup()
			documentation = &markup
		}
	}
	o.items = append(o.items, completionItem{
		Label: label, FilterText: filter, Kind: kind, Detail: detail,
		Documentation: documentation, TextEdit: textEdit{Range: o.span, NewText: replacement},
	})
	return true
}

func (o *completionItems) name(qualified string, kind int, detail string, docs ...docTarget) bool {
	if !(kind == completionVariable && o.context.Variables || kind == completionFunction && o.context.Functions || kind == completionClass && o.context.Classes) {
		return false
	}
	name, found := strings.CutPrefix(qualified, o.context.Qualifier)
	if !found || name == "" {
		return false
	}
	if part, _, more := strings.Cut(name, interfaces.ModuleSep); more {
		o.namespace(part, detail, kind == completionVariable)
		return false
	}
	label, replacement := name, name
	if kind == completionVariable && o.context.Qualifier == "" {
		label = "$" + name
		if !o.context.HasDollar {
			replacement = label
		}
	}
	return o.add(label, name, replacement, kind, detail, docs...)
}

func (o *completionItems) namespace(name, detail string, variable bool, docs ...docTarget) {
	label := name + interfaces.ModuleSep
	replacement := label
	if variable && o.context.Qualifier == "" && !o.context.HasDollar {
		replacement = "$" + replacement
	}
	o.add(label, name, replacement, completionModule, detail, docs...)
}

func (o *completionItems) resourceKinds() {
	for _, name := range engine.RegisteredResourcesNames() {
		if o.context.CapitalizedKind {
			parts := strings.Split(name, interfaces.ClassSep)
			for i, part := range parts {
				parts[i] = capitalizedCompletionIdentifier(part)
			}
			name = strings.Join(parts, interfaces.ClassSep)
		}
		if member, ok := strings.CutPrefix(name, o.context.Qualifier); ok && strings.HasPrefix(member, o.context.Prefix) {
			o.add(name, member, member, completionClass, "resource kind", docTarget{Resource: nativeCatalog().resource(name), written: name})
		}
	}
}

func capitalizedCompletionIdentifier(name string) string {
	if first, size := utf8.DecodeRuneInString(name); size > 0 && first >= 'a' && first <= 'z' {
		return string(first-'a'+'A') + name[size:]
	}
	return name
}

func (o *completionItems) resourceFields() {
	meta := capitalizedCompletionIdentifier(ast.MetaField)
	metaDoc := docTarget{kind: docMetaNamespace}
	switch o.context.FieldDelimiter {
	case ":":
		o.add(meta+":", meta, meta, completionModule, "resource metaparameters", metaDoc)
		return
	case "":
		o.add(meta+":", meta, meta+":", completionModule, "resource metaparameters", metaDoc)
	}
	o.add(meta, meta, meta, completionProperty, ast.ResourceMetaType().String(), metaDoc)
	for field := range ast.ResourceEdgeFields {
		name := capitalizedCompletionIdentifier(field)
		o.add(name, name, name, completionProperty, "resource relationship", docTarget{kind: docRelationship, written: name})
	}
	resource := nativeCatalog().resource(o.context.FieldKind)
	if resource == nil {
		return
	}
	for i := range resource.Fields {
		field := &resource.Fields[i]
		if !o.context.UsedFields[field.Name] {
			o.add(field.Name, field.Name, field.Name, completionProperty, field.Type, docTarget{Resource: resource, Field: field})
		}
	}
}

func (o *completionItems) resourceMetaProperties() {
	catalog := nativeCatalog()
	for i := range catalog.metaFields {
		field := &catalog.metaFields[i]
		if !o.context.UsedFields[field.Name] {
			o.add(field.Name, field.Name, field.Name, completionProperty, field.Type, docTarget{Field: field})
		}
	}
}

func completionType(typ *types.Type, fallback string) string {
	if typ != nil {
		return typ.String()
	}
	return fallback
}

var completionInitialScope = sync.OnceValues(func() (*interfaces.Scope, error) {
	return lang.InitialScope("")
})

func (w *completionWorkspace) visibleNames(o *completionItems, text string) {
	c := o.context
	qualifier := strings.TrimSuffix(c.Qualifier, interfaces.ModuleSep)
	namespace, _, _ := strings.Cut(qualifier, interfaces.ModuleSep)
	seenAliases := make(map[string]bool)
	var classFiles map[string]*docFile
	var local *docFile
	if c.Classes && len(c.Scopes) > 0 {
		file := c.Scopes[len(c.Scopes)-1].Program
		if file != nil {
			local = newDocFile(text, file)
		}
	}
	for _, scope := range c.Scopes {
		if scope.Program != nil {
			for _, stmt := range scope.Program.Body {
				switch stmt := stmt.(type) {
				case *ast.StmtBind:
					o.name(stmt.Ident, completionVariable, completionType(stmt.Type, "variable"))
				case *ast.StmtFunc:
					o.name(stmt.Name, completionFunction, completionType(stmt.Type, "function"))
				case *ast.StmtClass:
					if o.name(stmt.Name, completionClass, "class") && local != nil {
						o.classDocumentation(local, stmt, stmt.Name)
					}
				}
			}
		}
		for _, arg := range scope.Args {
			o.name(arg.Name, completionVariable, completionType(arg.Type, "parameter"))
		}
		if scope.Program == nil {
			continue
		}
		for _, stmt := range scope.Program.Body {
			imp, ok := stmt.(*ast.StmtImport)
			if !ok {
				continue
			}
			info, alias := docImport(imp)
			if info == nil {
				continue
			}
			bare := alias == interfaces.BareSymbol
			var module *docModule
			if info.IsSystem {
				module = nativeCatalog().module(imp.Name)
			}
			if !bare {
				if namespace == "" && seenAliases[alias] {
					continue
				}
				seenAliases[alias] = true
				if namespace == "" {
					o.namespace(alias, imp.Name, c.HasDollar, docTarget{Module: module, written: imp.Alias})
					continue
				}
				if alias != namespace {
					continue
				}
			}
			prefix := ""
			if !bare {
				prefix = alias + interfaces.ModuleSep
			}
			exports := w.importScope(info, c.Classes)
			for _, name := range exports.Variables {
				o.name(prefix+name, completionVariable, imp.Name, module.member(name, "var", "$"+prefix+name))
			}
			for _, name := range exports.Functions {
				o.name(prefix+name, completionFunction, imp.Name, module.member(name, "function", prefix+name))
			}
			for _, name := range exports.Classes {
				written := prefix + name
				if !o.name(written, completionClass, imp.Name, module.member(name, "class", written)) {
					continue
				}
				if declaration, ok := exports.ClassDeclarations[name]; ok {
					filename := declaration.Span.Path
					file, parsed := classFiles[filename]
					if !parsed {
						file = parseDocFile(declaration.Text, declaration.Span.Start)
						if classFiles == nil {
							classFiles = make(map[string]*docFile)
						}
						classFiles[filename] = file
					}
					if file != nil {
						if class := file.classAtDeclaration(declaration.Span.Start); class != nil {
							o.classDocumentation(file, class, written)
						}
					}
				}
			}
		}
	}
	initial, err := completionInitialScope()
	if err != nil {
		return
	}
	if c.Functions && namespace == "" {
		for name := range initial.Functions {
			// Compiler-internal operators are not valid written identifiers.
			if !strings.HasPrefix(name, "_") {
				o.name(name, completionFunction, "builtin function", docTarget{Symbol: nativeCatalog().symbol("", name, false), written: name})
			}
		}
	}
	if c.Variables {
		for name := range initial.Variables {
			if first, _, qualified := strings.Cut(name, interfaces.ModuleSep); qualified && seenAliases[first] {
				continue
			}
			o.name(name, completionVariable, "builtin variable", docTarget{Symbol: nativeCatalog().symbol("", name, true), written: "$" + name})
		}
	}
}

func (o *completionItems) classDocumentation(file *docFile, class *ast.StmtClass, written string) {
	format := o.format
	if format == "" {
		format = hoverMarkdown
	}
	if card := file.includeCard(class, written, format); card != nil {
		markup := card.markup()
		o.items[len(o.items)-1].Documentation = &markup
	}
}

func (m *docModule) member(name, kind, written string) docTarget {
	if m != nil {
		for i := range m.Symbols {
			symbol := &m.Symbols[i]
			if symbol.Name == name && symbol.Kind == kind {
				return docTarget{Module: m, Symbol: symbol, written: written}
			}
		}
	}
	return docTarget{}
}
