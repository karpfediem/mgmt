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
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/purpleidea/mgmt/lang/analysis"
	langUtil "github.com/purpleidea/mgmt/lang/util"
)

var (
	errRenameIncomplete = errors.New("Cannot verify rename in an incomplete workspace")
	errRenameUnresolved = errors.New("Cannot rename an unresolved or ambiguous binding")
	errRenameCollision  = errors.New("Rename conflicts with another name or changes a binding")
)

func (s *server) renameRequest(ctx context.Context, method string, id, params json.RawMessage) error {
	var p struct {
		TextDocument struct {
			URI string `json:"uri"`
		} `json:"textDocument"`
		Position struct {
			Line      *int `json:"line"`
			Character *int `json:"character"`
		} `json:"position"`
		NewName *string `json:"newName"`
	}
	if err := json.Unmarshal(params, &p); err != nil || p.TextDocument.URI == "" ||
		p.Position.Line == nil || p.Position.Character == nil || *p.Position.Line < 0 || *p.Position.Character < 0 {
		return s.fail(id, codeInvalidParams, "Invalid params")
	}
	prepare := method == "textDocument/prepareRename"
	var newName string
	if !prepare {
		if p.NewName == nil || !renameIdentifier(*p.NewName) {
			return s.fail(id, codeInvalidParams, "The new name must be an unqualified MCL identifier")
		}
		newName = *p.NewName
	}

	plan, err := s.planRename(ctx, p.TextDocument.URI, position{*p.Position.Line, *p.Position.Character}, newName)
	var result any
	switch {
	case prepare && (err != nil || plan == nil):
		result = json.RawMessage("null")
	case err != nil:
		return s.fail(id, codeRequestFailed, err.Error())
	case plan == nil:
		return s.fail(id, codeRequestFailed, errRenameUnresolved.Error())
	case prepare:
		rng := locationAt("", plan.workspace.sources[plan.origin.Path], plan.origin, 0, position{}).Range
		result = struct {
			Range       sourceRange `json:"range"`
			Placeholder string      `json:"placeholder"`
		}{rng, plan.oldName}
	default:
		result, err = s.renameEdit(ctx, plan, newName)
		if err != nil {
			return s.fail(id, codeRequestFailed, err.Error())
		}
	}
	return writeFrame(s.out, response{JSONRPC: jsonRPCVersion, ID: id, Result: result})
}

func renameIdentifier(name string) bool {
	return !strings.ContainsRune(name, '.') && langUtil.ValidateVarName(name) == nil
}

type renamePlan struct {
	workspace *workspaceDiscovery
	compiler  *analysis.WorkspaceSnapshot
	results   map[string]*analysis.Result
	target    analysis.Span
	origin    analysis.Span
	oldName   string
	edits     map[string][]analysis.Span
}

func (s *server) planRename(ctx context.Context, uri string, pos position, newName string) (*renamePlan, error) {
	filename := documentPath(uri)
	if filename == "" {
		return nil, nil
	}
	snapshot := s.snapshot()
	if snapshot.ambiguous[filename] {
		return nil, errRenameUnresolved
	}
	workspace := s.workspaceCandidates(ctx, snapshot, filename)
	if workspace == nil || workspace.incomplete || workspace.renameIncomplete || ctx.Err() != nil {
		// With only open buffers there is no way to rule out unopened importers.
		return nil, errRenameIncomplete
	}
	text, found := workspace.sources[filename]
	if !found {
		return nil, nil
	}
	offset, ok := offsetAt(text, pos)
	if !ok {
		return nil, nil
	}

	p := &renamePlan{
		workspace: workspace,
		compiler:  workspace.compiler(workspace.sources),
		results:   make(map[string]*analysis.Result),
	}
	for _, entry := range workspace.entries {
		result, err := p.baseline(ctx, entry)
		if err != nil {
			return nil, errRenameIncomplete
		}
		if result == nil {
			continue
		}
		origin, target, indexed := result.BindingAt(filename, offset)
		if !indexed {
			continue
		}
		if target.Path == "" || p.target.Path != "" && (p.target != target || p.origin != origin) {
			return nil, errRenameUnresolved
		}
		p.target, p.origin = target, origin
	}
	if p.target.Path == "" {
		return nil, nil
	}
	if !workspace.shared && s.sharedModuleSource(p.target.Path) {
		shared := s.sharedWorkspaceCandidates(ctx, snapshot, filename)
		if shared == nil || shared.incomplete || shared.renameIncomplete || ctx.Err() != nil {
			return nil, errRenameIncomplete
		}
		p.workspace = shared
		p.compiler = shared.compiler(shared.sources)
	}
	declarationText := workspace.sources[p.target.Path]
	if p.target.Start < 0 || p.target.End > len(declarationText) || p.target.Start >= p.target.End {
		return nil, errRenameUnresolved
	}
	p.oldName = declarationText[p.target.Start:p.target.End]
	if !renameIdentifier(p.oldName) {
		return nil, errRenameUnresolved
	}
	origin, ok := renameNameSpan(workspace.sources, p.origin, p.oldName)
	if !ok || offset < origin.Start && strings.Trim(text[p.origin.Start:origin.Start], "$ \t") != "" {
		return nil, nil // the cursor is on a namespace, not on this binding's name
	}
	p.origin = origin
	if err := p.collect(ctx, newName); err != nil {
		return nil, err
	}
	return p, nil
}

// baseline scopes a program once. Discovery treats every .mcl as a
// possible entry, but a metadata-owned main may not be runnable on its own
// (e.g. it needs its project's module path). Its metadata entry and every
// program which actually imports it are still checked.
func (p *renamePlan) baseline(ctx context.Context, entry string) (*analysis.Result, error) {
	if result, seen := p.results[entry]; seen {
		return result, nil
	}
	result, err := p.compiler.Bindings(ctx, entry)
	if err != nil && (ctx.Err() != nil || !p.workspace.metadataOwns(entry)) {
		return nil, errRenameIncomplete
	}
	p.results[entry] = result
	return result, nil
}

// collect follows importers of the declaration and of every edited use. A use
// can be compiled with different bindings under different parent metadata,
// even in a program that never reads the declaration being renamed.
func (p *renamePlan) collect(ctx context.Context, newName string) error {
	p.edits = make(map[string][]analysis.Span)
	seen := make(map[analysis.Span]bool)
	var pending []string
	add := func(span analysis.Span) bool {
		name, ok := renameNameSpan(p.workspace.sources, span, p.oldName)
		if !ok {
			return false
		}
		if !seen[name] {
			if len(p.edits[name.Path]) == 0 {
				pending = append(pending, name.Path)
			}
			seen[name] = true
			p.edits[name.Path] = append(p.edits[name.Path], name)
		}
		return true
	}
	collect := func(result *analysis.Result) bool {
		for span := range result.ReferencesTo(p.target, true) {
			if !add(span) {
				return false
			}
		}
		return true
	}
	for _, result := range p.results {
		if result == nil {
			continue
		}
		if !collect(result) {
			return errRenameUnresolved
		}
	}
	files := make(map[string]bool)
	for len(pending) > 0 {
		last := len(pending) - 1
		path := pending[last]
		pending = pending[:last]
		var entries []string
		p.workspace.visitDependents(path, func(program *workspaceProgram) {
			files[program.source] = true
			if program.entry != "" {
				entries = append(entries, program.entry)
			}
		})
		if len(entries) == 0 {
			return errRenameIncomplete
		}
		for _, entry := range entries {
			if _, analyzed := p.results[entry]; analyzed {
				continue
			}
			result, err := p.baseline(ctx, entry)
			if err != nil {
				return errRenameIncomplete
			}
			if result == nil {
				continue
			}
			if !collect(result) {
				return errRenameUnresolved
			}
		}
	}
	return p.checkSyntax(ctx, files, seen, newName)
}

// Compiler use spans can include '$', import qualifiers, and inter-token
// whitespace. Replace only the written final identifier.
func renameNameSpan(sources map[string]string, span analysis.Span, name string) (analysis.Span, bool) {
	text := sources[span.Path]
	start := span.End - len(name)
	if span.Start < 0 || start < span.Start || span.End > len(text) || text[start:span.End] != name ||
		(start > span.Start && !strings.ContainsRune("$. \t", rune(text[start-1]))) {
		return analysis.Span{}, false
	}
	span.Start = start
	return span, true
}

// renameDocumentEdit is the versioned TextDocumentEdit variant of WorkspaceEdit.
type renameDocumentEdit struct {
	TextDocument struct {
		URI     string `json:"uri"`
		Version *int32 `json:"version"`
	} `json:"textDocument"`
	Edits []textEdit `json:"edits"`
}

func (s *server) renameEdit(ctx context.Context, p *renamePlan, newName string) (any, error) {
	result := struct {
		Changes         *map[string][]textEdit `json:"changes,omitempty"`
		DocumentChanges *[]renameDocumentEdit  `json:"documentChanges,omitempty"`
	}{}
	var documents []renameDocumentEdit
	var changes map[string][]textEdit
	if s.renameDocumentChanges {
		documents = make([]renameDocumentEdit, 0, len(p.edits))
		result.DocumentChanges = &documents
	} else {
		changes = make(map[string][]textEdit, len(p.edits))
		result.Changes = &changes
	}
	delta := len(newName) - len(p.oldName)
	if newName == p.oldName {
		return result, nil
	}
	files := maps.Clone(p.workspace.sources)
	snapshot := s.snapshot()
	for _, path := range slices.Sorted(maps.Keys(p.edits)) {
		spans := p.edits[path]
		slices.SortFunc(spans, func(a, b analysis.Span) int { return cmp.Compare(a.Start, b.Start) })
		uri, text := workspaceSource(p.workspace, path)
		var version *int32
		if openURI, ok := snapshot.uris[path]; ok {
			doc := s.documents[openURI]
			uri, version = openURI, &doc.version
		}
		if documentPath(uri) != path {
			return nil, errRenameIncomplete
		}
		var next strings.Builder
		next.Grow(len(text) + delta*len(spans))
		edits := make([]textEdit, 0, len(spans))
		previous, pos := 0, position{}
		for _, span := range spans {
			if span.Start < previous {
				return nil, errRenameUnresolved
			}
			rng := locationAt(uri, text, span, previous, pos).Range
			edits = append(edits, textEdit{Range: rng, NewText: newName})
			next.WriteString(text[previous:span.Start])
			next.WriteString(newName)
			previous, pos = span.End, rng.End
		}
		next.WriteString(text[previous:])
		files[path] = next.String()
		if result.DocumentChanges != nil {
			document := renameDocumentEdit{Edits: edits}
			document.TextDocument.URI, document.TextDocument.Version = uri, version
			documents = append(documents, document)
		} else {
			changes[uri] = edits
		}
	}

	compiler := p.workspace.compiler(files)
	for entry, before := range p.results {
		if before == nil {
			continue
		}
		after, err := compiler.Bindings(ctx, entry)
		if err != nil || !p.preservesBindings(before, after, delta) {
			return nil, errRenameCollision
		}
	}
	return result, nil
}

func (p *renamePlan) preservesBindings(before, after *analysis.Result, delta int) bool {
	translate := func(span analysis.Span) analysis.Span {
		if delta == 0 {
			return span
		}
		spans := p.edits[span.Path]
		count := func(offset int) int {
			return sort.Search(len(spans), func(i int) bool { return spans[i].End > offset })
		}
		span.Start += delta * count(span.Start)
		span.End += delta * count(span.End)
		return span
	}
	if before.HasDeclaration(p.target) != after.HasDeclaration(translate(p.target)) {
		return false
	}
	uses := make(map[analysis.Span]analysis.BindingUse)
	for span, binding := range after.BindingUses() {
		uses[span] = binding
	}
	// Compare every occurrence, not just edited ones: the new declaration
	// might capture an otherwise unchanged use of the requested name.
	for span, binding := range before.BindingUses() {
		span = translate(span)
		binding.Declaration = translate(binding.Declaration)
		if current, found := uses[span]; !found || current != binding {
			return false
		}
		delete(uses, span)
	}
	return len(uses) == 0
}
