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
	"net/url"
	"path"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/purpleidea/mgmt/lang/analysis"
	"github.com/purpleidea/mgmt/lang/interfaces"
	"github.com/purpleidea/mgmt/lang/parser"
)

// localFilePath decodes a local file URI without consulting the filesystem.
func localFilePath(uri string) string {
	u, err := url.Parse(uri)
	if err != nil || u.Scheme != "file" || u.Opaque != "" || u.User != nil ||
		(u.Host != "" && !strings.EqualFold(u.Host, "localhost")) ||
		u.ForceQuery || u.RawQuery != "" || strings.Contains(uri, "#") {
		return ""
	}
	if !path.IsAbs(u.Path) || strings.HasPrefix(u.Path, "//") ||
		strings.ContainsAny(u.Path, "\x00\\") || !utf8.ValidString(u.Path) {
		return ""
	}
	return u.Path
}

// documentPath maps local MCL file URIs to logical compiler paths.
func documentPath(uri string) string {
	filename := inputPath(uri)
	if path.Ext(filename) != interfaces.DotFileNameExtension {
		return ""
	}
	return filename
}

func inputPath(uri string) string {
	filename := localFilePath(uri)
	if !workspaceSourceName(filename) {
		return ""
	}
	return path.Clean(filename)
}

type referenceSnapshot struct {
	files       map[string]string
	uris        map[string]string
	ambiguous   map[string]bool
	hasMetadata bool
	results     map[string]*analysis.Result
}

func (s *server) snapshot() *referenceSnapshot {
	if s.references != nil {
		return s.references
	}
	snapshot := &referenceSnapshot{
		files: make(map[string]string),
		uris:  make(map[string]string),
	}
	for uri, doc := range s.documents {
		if doc.path == "" {
			continue
		}
		if _, duplicate := snapshot.uris[doc.path]; duplicate {
			// Aliases with separate open buffers cannot safely share one
			// compiler path. Don't pick a snapshot based on map order.
			if snapshot.ambiguous == nil {
				snapshot.ambiguous = make(map[string]bool)
			}
			snapshot.ambiguous[doc.path] = true
			delete(snapshot.files, doc.path)
			continue
		}
		snapshot.uris[doc.path] = uri
		snapshot.files[doc.path] = doc.text
		if path.Base(doc.path) == interfaces.MetadataFilename {
			snapshot.hasMetadata = true
		}
	}
	s.references = snapshot
	return snapshot
}

func (s *referenceSnapshot) openMCL() map[string]string {
	if !s.hasMetadata {
		return s.files
	}
	files := make(map[string]string, len(s.files))
	for filename, text := range s.files {
		if path.Ext(filename) == interfaces.DotFileNameExtension {
			files[filename] = text
		}
	}
	return files
}

type location struct {
	URI   string      `json:"uri"`
	Range sourceRange `json:"range"`
}

type markupContent struct {
	Kind  string `json:"kind"`
	Value string `json:"value"`
}

type hover struct {
	Contents markupContent `json:"contents"`
	Range    *sourceRange  `json:"range,omitempty"`
}

func (s *server) referenceRequest(ctx context.Context, method string, id, params json.RawMessage) error {
	var p struct {
		TextDocument struct {
			URI string `json:"uri"`
		} `json:"textDocument"`
		Position struct {
			Line      *int `json:"line"`
			Character *int `json:"character"`
		} `json:"position"`
		Context json.RawMessage `json:"context"`
	}
	if err := json.Unmarshal(params, &p); err != nil || p.TextDocument.URI == "" ||
		p.Position.Line == nil || p.Position.Character == nil || *p.Position.Line < 0 || *p.Position.Character < 0 {
		return s.fail(id, codeInvalidParams, "Invalid params")
	}
	var includeDeclaration bool
	if method == "textDocument/references" {
		var referenceContext struct {
			IncludeDeclaration *bool `json:"includeDeclaration"`
		}
		if err := json.Unmarshal(p.Context, &referenceContext); err != nil || referenceContext.IncludeDeclaration == nil {
			return s.fail(id, codeInvalidParams, "Invalid params")
		}
		includeDeclaration = *referenceContext.IncludeDeclaration
	}
	result, failure := s.reference(ctx, method, p.TextDocument.URI, position{*p.Position.Line, *p.Position.Character}, includeDeclaration)
	if failure != nil {
		return s.fail(id, failure.Code, failure.Message)
	}
	if result == nil {
		if method == "textDocument/references" {
			result = []location{}
		} else {
			result = json.RawMessage("null")
		}
	}
	return writeFrame(s.out, response{JSONRPC: jsonRPCVersion, ID: id, Result: result})
}

func (s *server) reference(ctx context.Context, method, uri string, pos position, includeDeclaration bool) (any, *responseError) {
	doc, open := s.documents[uri]
	isHover := method == "textDocument/hover"
	filename := documentPath(uri)
	documents := hoverDocumentation{format: s.hoverFormat}
	if isHover {
		imports := completionWorkspace{ctx: ctx, server: s, entry: filename}
		defer imports.close()
		documents.importClasses = imports.importClasses
	}
	if filename == "" {
		if isHover && open {
			if offset, ok := offsetAt(doc.text, pos); ok {
				const untitled = "/untitled.mcl"
				checked, _ := analysis.Analyze(ctx, untitled, map[string]string{untitled: doc.text})
				var ref analysis.Reference
				if checked != nil {
					ref, _ = checked.Lookup(untitled, offset)
				}
				documents.untitledURI = uri
				return documents.hover(doc.text, offset, checked, untitled, ref), nil
			}
		}
		return nil, nil
	}
	snapshot := s.snapshot()
	if snapshot.ambiguous[filename] {
		return nil, nil
	}
	if isHover && open {
		if result := resourceMetaHover(doc.text, doc.metaFields, pos, s.hoverFormat); result != nil {
			return result, nil
		}
	}
	var importQuery *workspaceImportQuery
	if isHover || method == "textDocument/definition" {
		importQuery = &workspaceImportQuery{source: filename, position: pos, hover: isHover}
	}
	if len(s.roots) != 0 || s.modulePath != "" {
		workspace := s.workspace.discover(ctx, s.roots, s.modulePath, snapshot.files, snapshot.ambiguous, filename, s.sharedModuleSource(filename), importQuery)
		if workspace != nil {
			if workspace.incomplete {
				return nil, &responseError{Code: codeRequestFailed, Message: "Workspace analysis limit exceeded"}
			}
			if importQuery != nil && importQuery.selected != nil {
				return importQuery.result(workspace, snapshot, s.hoverFormat), nil
			}
			if isHover && !open {
				if text, found := workspace.sources[filename]; found {
					_, metaFields, _ := parseDocument(text, false)
					if result := resourceMetaHover(text, metaFields, pos, s.hoverFormat); result != nil {
						return result, nil
					}
				}
			}
			return s.workspaceReference(ctx, snapshot, workspace, method, filename, pos, includeDeclaration, documents)
		}
	}
	if snapshot.uris[filename] != uri {
		return nil, nil
	}
	if s.modulePath != "" || importQuery != nil && importQuery.at(doc.text) != nil {
		if g := s.forwardWorkspace(ctx, filename); g != nil {
			defer g.close()
			g.importQuery = importQuery
			g.addEntry(g.metadataEntry(filename))
			view := g.discovery(filename)
			if view.incomplete {
				return nil, &responseError{Code: codeRequestFailed, Message: "Workspace analysis limit exceeded"}
			}
			if importQuery != nil && importQuery.selected != nil {
				return importQuery.result(view, snapshot, s.hoverFormat), nil
			}
			return s.workspaceReference(ctx, snapshot, view, method, filename, pos, includeDeclaration, documents)
		}
	}
	offset, ok := offsetAt(doc.text, pos)
	if !ok {
		return nil, nil
	}
	if snapshot.results == nil {
		snapshot.results = make(map[string]*analysis.Result)
	}
	result, analyzed := snapshot.results[filename]
	if !analyzed {
		// A type-check error can still leave valid variable bindings.
		// A parse or scope error leaves no result for this snapshot.
		result, _ = analysis.Analyze(ctx, filename, snapshot.openMCL())
		snapshot.results[filename] = result
	}
	return openReferenceAt(ctx, result, snapshot, method, filename, offset, includeDeclaration, documents), nil
}

func (s *server) workspaceReference(ctx context.Context, snapshot *referenceSnapshot, workspace *workspaceDiscovery, method, filename string, pos position, includeDeclaration bool, documents hoverDocumentation) (any, *responseError) {
	var failure *responseError
	expand := func(path string) *workspaceDiscovery {
		if workspace.shared || !s.sharedModuleSource(path) {
			return nil
		}
		shared := s.workspaceCandidates(ctx, snapshot, path)
		if shared != nil && shared.incomplete {
			failure = &responseError{Code: codeRequestFailed, Message: "Workspace analysis limit exceeded"}
			return nil
		}
		return shared
	}
	result := workspaceReference(ctx, workspace, method, filename, pos, includeDeclaration, documents, expand)
	return result, failure
}

func workspaceReference(ctx context.Context, workspace *workspaceDiscovery, method, filename string, pos position, includeDeclaration bool, documents hoverDocumentation, expand func(string) *workspaceDiscovery) any {
	text, found := workspace.sources[filename]
	if !found {
		return nil
	}
	offset, ok := offsetAt(text, pos)
	if !ok {
		return nil
	}
	compiler := workspace.compiler(workspace.sources)
	isReferences := method == "textDocument/references"
	isHover := method == "textDocument/hover"
	var target analysis.Span
	var registry string
	var embedded bool
	var typ string
	var typeConflict bool
	var checked *analysis.Result
	var indexed bool
	var pending []*analysis.Result
	var spans map[analysis.Span]struct{}
	var seen map[string]bool
	if isReferences {
		seen = make(map[string]bool, len(workspace.entries))
		spans = make(map[analysis.Span]struct{})
	}
	collect := func(result *analysis.Result) {
		for span := range result.ReferencesTo(target, includeDeclaration) {
			spans[span] = struct{}{}
		}
	}
	for _, entry := range workspace.entries {
		if isReferences {
			seen[entry] = true
		}
		result, _ := compiler.Analyze(ctx, entry, nil)
		if result == nil {
			continue
		}
		var current analysis.Span
		var ok bool
		if isReferences {
			current, ok = result.ReferenceTarget(filename, offset)
		} else {
			var ref analysis.Reference
			ref, ok = result.Lookup(filename, offset)
			if isHover && !ok && offset > 0 {
				// Documentation includes the end of a written name. Resolve
				// it consistently across callers before picking any source.
				ref, ok = result.Lookup(filename, offset-1)
			}
			current = ref.Declaration
			if ok {
				if indexed && (registry != ref.Registry || embedded != ref.Embedded) {
					return nil // the same occurrence does not have one registry origin
				}
				registry, embedded = ref.Registry, ref.Embedded
				checked = result
			} else if checked == nil {
				if _, containsSource := result.Source(filename); containsSource {
					checked = result
				}
			}
			if isHover && ref.Type != "" {
				typeConflict = typeConflict || typ != "" && typ != ref.Type
				typ = ref.Type
			}
		}
		if !ok {
			if isReferences {
				pending = append(pending, result)
			}
			continue
		}
		if indexed && current != target {
			return nil // there is no unique declaration across the callers
		}
		target, indexed = current, true
		if isReferences {
			collect(result)
		}
	}
	if isHover {
		if typeConflict {
			typ = "" // different callers inferred different types
		}
		return documents.hover(text, offset, checked, filename, analysis.Reference{
			Declaration: target, Type: typ, Registry: registry, Embedded: embedded,
		})
	}
	if target.Path == "" {
		if !isReferences {
			if root := goDefinitionRoot(); root != "" {
				return goCatalogDefinition(ctx, root, docTargetAt(text, offset, checked, filename))
			}
		}
		return nil
	}
	if !isReferences {
		uri, text := workspaceSource(workspace, target.Path)
		if uri == "" {
			return nil
		}
		return locationAt(uri, text, target, 0, position{})
	}
	for _, result := range pending {
		collect(result)
	}
	var expanded *workspaceDiscovery
	if target.Path != filename {
		// The queried file may be just one of several independent programs
		// using this declaration. Search from the declaration, not just the use.
		entryView := workspace
		if expanded = expand(target.Path); expanded != nil {
			entryView = expanded
			compiler = expanded.compiler(expanded.sources)
		}
		for _, entry := range entryView.entriesFor(target.Path) {
			if seen[entry] {
				continue
			}
			if result, _ := compiler.Analyze(ctx, entry, nil); result != nil {
				collect(result)
			}
		}
	}
	ordered := make([]analysis.Span, 0, len(spans))
	for span := range spans {
		ordered = append(ordered, span)
	}
	slices.SortFunc(ordered, func(a, b analysis.Span) int {
		if c := cmp.Compare(a.Path, b.Path); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Start, b.Start); c != 0 {
			return c
		}
		return cmp.Compare(a.End, b.End)
	})
	return referenceLocations(ordered, func(path string) (string, string) {
		if expanded != nil {
			if uri, text := workspaceSource(expanded, path); uri != "" {
				return uri, text
			}
		}
		return workspaceSource(workspace, path)
	})
}

func workspaceSource(workspace *workspaceDiscovery, filename string) (string, string) {
	text, found := workspace.sources[filename]
	if !found {
		return "", ""
	}
	return (&url.URL{Scheme: "file", Path: filename}).String(), text
}

func openReferenceAt(ctx context.Context, result *analysis.Result, snapshot *referenceSnapshot, method, filename string, offset int, includeDeclaration bool, documents hoverDocumentation) any {
	source := func(path string) (string, string) {
		return snapshot.uris[path], snapshot.files[path]
	}
	if method == "textDocument/references" {
		if result == nil {
			return nil
		}
		spans := result.References(filename, offset, includeDeclaration)
		return referenceLocations(spans, source)
	}
	var ref analysis.Reference
	if result != nil {
		ref, _ = result.Lookup(filename, offset)
	}
	text := snapshot.files[filename]
	if method == "textDocument/hover" {
		return documents.hover(text, offset, result, filename, ref)
	}
	if span := ref.Declaration; span.Path != "" {
		if uri, sourceText := source(span.Path); uri != "" {
			return locationAt(uri, sourceText, span, 0, position{})
		}
		return nil
	}
	if root := goDefinitionRoot(); root != "" {
		return goCatalogDefinition(ctx, root, docTargetAt(text, offset, result, filename))
	}
	return nil
}

func referenceLocations(spans []analysis.Span, source func(string) (string, string)) []location {
	locations := make([]location, 0, len(spans))
	var filename, uri, text string
	var previous int
	var pos position
	// Spans are ordered by path and offset, so scan each source only forward.
	for _, span := range spans {
		if span.Path != filename {
			filename = span.Path
			uri, text = source(filename)
			previous, pos = 0, position{}
		}
		if uri == "" {
			continue
		}
		loc := locationAt(uri, text, span, previous, pos)
		locations = append(locations, loc)
		previous, pos = span.Start, loc.Range.Start
	}
	return locations
}

func resourceMetaHover(text string, fields []parser.ResourceMetaSpan, pos position, format string) *hover {
	if len(fields) == 0 {
		return nil
	}
	offset, ok := offsetAt(text, pos)
	if !ok {
		return nil
	}
	i := sort.Search(len(fields), func(i int) bool { return fields[i].KeyEnd > offset })
	if i == len(fields) {
		return nil
	}
	field := fields[i]
	start, end := field.KeyStart, field.KeyEnd
	if offset < start {
		start, end = field.NamespaceStart, field.NamespaceEnd
	}
	if offset < start || offset >= end {
		return nil
	}
	entry := nativeCatalog().meta(strings.ToLower(field.Property))
	if entry == nil {
		return nil
	}
	card := (docTarget{Field: entry}).card(format)
	result := card.result(text, docSpan{start, end})
	return &result
}

func locationAt(uri, text string, span analysis.Span, previous int, pos position) location {
	start := advancePosition(text, previous, span.Start, pos)
	end := advancePosition(text, span.Start, span.End, start)
	return location{URI: uri, Range: sourceRange{Start: start, End: end}}
}

// offsetAt converts an LSP position to a byte offset. A position past the
// end of a line is its end; the middle of a surrogate pair has no UTF-8 offset.
func offsetAt(text string, pos position) (int, bool) {
	start := 0
	for range pos.Line {
		i := strings.IndexAny(text[start:], "\r\n")
		if i < 0 {
			return 0, false
		}
		start += i + 1
		if text[start-1] == '\r' && start < len(text) && text[start] == '\n' {
			start++
		}
	}
	remaining := pos.Character
	for i, r := range text[start:] {
		if remaining == 0 || r == '\r' || r == '\n' {
			return start + i, true
		}
		remaining -= utf16Width(r)
		if remaining < 0 {
			return 0, false
		}
	}
	return len(text), true
}

// advancePosition converts the bytes between two identifier boundaries to
// UTF-16 positions without rescanning the prefix.
func advancePosition(text string, from, to int, pos position) position {
	for i, r := range text[from:to] {
		switch r {
		case '\n':
			if from+i > 0 && text[from+i-1] == '\r' { // Already counted at CR.
				continue
			}
			fallthrough
		case '\r':
			pos = position{Line: pos.Line + 1}
		default:
			pos.Character += utf16Width(r)
		}
	}
	return pos
}
