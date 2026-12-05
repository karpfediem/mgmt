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
	engineUtil "github.com/purpleidea/mgmt/engine/util"
	"github.com/purpleidea/mgmt/lang"
	"github.com/purpleidea/mgmt/lang/ast"
	"github.com/purpleidea/mgmt/lang/interfaces"
	"github.com/purpleidea/mgmt/lang/parser"
	"github.com/purpleidea/mgmt/lang/types"
	langUtil "github.com/purpleidea/mgmt/lang/util"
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
	Label      string   `json:"label"`
	Kind       int      `json:"kind"`
	Detail     string   `json:"detail,omitempty"`
	FilterText string   `json:"filterText"`
	TextEdit   textEdit `json:"textEdit"`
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
	out := completionItems{items: []completionItem{}}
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
			workspace.visibleNames(&out)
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
	span    sourceRange
	seen    map[completionKey]bool
	items   []completionItem
}

type completionKey struct {
	label string
	kind  int
}

func (o *completionItems) add(label, filter, replacement string, kind int, detail string) {
	if !strings.HasPrefix(filter, o.context.Prefix) {
		return
	}
	key := completionKey{label, kind}
	if o.seen[key] {
		return
	}
	if o.seen == nil {
		o.seen = make(map[completionKey]bool)
	}
	o.seen[key] = true
	o.items = append(o.items, completionItem{
		Label: label, FilterText: filter, Kind: kind, Detail: detail,
		TextEdit: textEdit{Range: o.span, NewText: replacement},
	})
}

func (o *completionItems) name(qualified string, kind int, detail string) {
	if !(kind == completionVariable && o.context.Variables || kind == completionFunction && o.context.Functions || kind == completionClass && o.context.Classes) {
		return
	}
	name, found := strings.CutPrefix(qualified, o.context.Qualifier)
	if !found || name == "" {
		return
	}
	if part, _, more := strings.Cut(name, interfaces.ModuleSep); more {
		o.namespace(part, detail, kind == completionVariable)
		return
	}
	label, replacement := name, name
	if kind == completionVariable && o.context.Qualifier == "" {
		label = "$" + name
		if !o.context.HasDollar {
			replacement = label
		}
	}
	o.add(label, name, replacement, kind, detail)
}

func (o *completionItems) namespace(name, detail string, variable bool) {
	label := name + interfaces.ModuleSep
	replacement := label
	if variable && o.context.Qualifier == "" && !o.context.HasDollar {
		replacement = "$" + replacement
	}
	o.add(label, name, replacement, completionModule, detail)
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
		if member, ok := strings.CutPrefix(name, o.context.Qualifier); ok {
			o.add(name, member, member, completionClass, "resource kind")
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
	switch o.context.FieldDelimiter {
	case ":":
		o.add(meta+":", meta, meta, completionModule, "resource metaparameters")
		return
	case "":
		o.add(meta+":", meta, meta+":", completionModule, "resource metaparameters")
	}
	o.add(meta, meta, meta, completionProperty, ast.ResourceMetaType().String())
	for field := range ast.ResourceEdgeFields {
		name := capitalizedCompletionIdentifier(field)
		o.add(name, name, name, completionProperty, "resource relationship")
	}
	fields, err := engineUtil.LangFieldNameToStructType(o.context.FieldKind)
	if err != nil {
		return
	}
	for name, typ := range fields {
		if !o.context.UsedFields[name] && parser.IsResourceFieldIdentifier(name) {
			o.add(name, name, name, completionProperty, typ.String())
		}
	}
}

func (o *completionItems) resourceMetaProperties() {
	for name, typ := range ast.ResourceMetaType().Map {
		if !o.context.UsedFields[name] {
			o.add(name, name, name, completionProperty, typ.String())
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

func (w *completionWorkspace) visibleNames(o *completionItems) {
	c := o.context
	qualifier := strings.TrimSuffix(c.Qualifier, interfaces.ModuleSep)
	namespace, _, _ := strings.Cut(qualifier, interfaces.ModuleSep)
	seenAliases := make(map[string]bool)
	for _, scope := range c.Scopes {
		if scope.Program != nil {
			for _, stmt := range scope.Program.Body {
				switch stmt := stmt.(type) {
				case *ast.StmtBind:
					o.name(stmt.Ident, completionVariable, completionType(stmt.Type, "variable"))
				case *ast.StmtFunc:
					o.name(stmt.Name, completionFunction, completionType(stmt.Type, "function"))
				case *ast.StmtClass:
					o.name(stmt.Name, completionClass, "class")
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
			info, err := langUtil.ParseImportName(imp.Name)
			if err != nil {
				continue
			}
			alias := imp.Alias
			if alias == "" {
				alias = info.Alias
			}
			bare := alias == interfaces.BareSymbol
			if !bare {
				if seenAliases[alias] {
					continue
				}
				seenAliases[alias] = true
				if namespace == "" {
					o.namespace(alias, imp.Name, c.HasDollar)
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
			variables, functions, classes := w.importScope(info)
			for _, name := range variables {
				o.name(prefix+name, completionVariable, imp.Name)
			}
			for _, name := range functions {
				o.name(prefix+name, completionFunction, imp.Name)
			}
			for _, name := range classes {
				o.name(prefix+name, completionClass, imp.Name)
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
				o.name(name, completionFunction, "builtin function")
			}
		}
	}
	if c.Variables {
		for name := range initial.Variables {
			if first, _, qualified := strings.Cut(name, interfaces.ModuleSep); qualified && seenAliases[first] {
				continue
			}
			o.name(name, completionVariable, "builtin variable")
		}
	}
}
