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
	"net/url"
	"path"
	"strings"
	"unicode/utf8"

	"github.com/purpleidea/mgmt/lang/analysis"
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
	filename := localFilePath(uri)
	if path.Ext(filename) != ".mcl" {
		return ""
	}
	return path.Clean(filename)
}

type referenceProject struct {
	root, entry string
}

func (p *referenceProject) contains(filename string) bool {
	suffix, ok := strings.CutPrefix(filename, p.root)
	return ok && suffix != "" && (p.root == "/" || suffix[0] == '/')
}

type referenceSnapshot struct {
	files   map[string]string
	uris    map[string]string
	results map[string]*analysis.Result
}

func (s *server) snapshot() *referenceSnapshot {
	if s.references != nil {
		return s.references
	}
	snapshot := &referenceSnapshot{
		files: make(map[string]string),
		uris:  make(map[string]string),
	}
	if s.project == nil {
		snapshot.results = make(map[string]*analysis.Result)
	}
	for uri, doc := range s.documents {
		if doc.path == "" || s.project != nil && !s.project.contains(doc.path) {
			continue
		}
		if _, duplicate := snapshot.uris[doc.path]; duplicate {
			// Aliases with separate open buffers cannot safely share one
			// compiler path. Don't pick a snapshot based on map order.
			snapshot.uris[doc.path] = ""
			delete(snapshot.files, doc.path)
			continue
		}
		snapshot.uris[doc.path] = uri
		snapshot.files[doc.path] = doc.text
	}
	s.references = snapshot
	return snapshot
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
	result := s.reference(ctx, method, p.TextDocument.URI, position{*p.Position.Line, *p.Position.Character}, includeDeclaration)
	if result == nil {
		if method == "textDocument/references" {
			result = []location{}
		} else {
			result = json.RawMessage("null")
		}
	}
	return writeFrame(s.out, response{JSONRPC: jsonRPCVersion, ID: id, Result: result})
}

func (s *server) reference(ctx context.Context, method, uri string, pos position, includeDeclaration bool) any {
	if s.project != nil {
		return s.projectReference(ctx, method, uri, pos, includeDeclaration)
	}
	doc := s.documents[uri]
	if doc.path == "" {
		return nil
	}
	offset, ok := offsetAt(doc.text, pos)
	if !ok {
		return nil
	}
	snapshot := s.snapshot()
	if snapshot.uris[doc.path] != uri {
		return nil
	}
	result, analyzed := snapshot.results[doc.path]
	if !analyzed {
		// A type-check error can still leave valid variable bindings.
		// A parse or scope error leaves no result for this snapshot.
		result, _ = analysis.Analyze(ctx, doc.path, snapshot.files)
		snapshot.results[doc.path] = result
	}
	return s.referenceAt(result, snapshot, method, doc.path, offset, includeDeclaration)
}

func (s *server) projectReference(ctx context.Context, method, uri string, pos position, includeDeclaration bool) any {
	filename := documentPath(uri)
	if !s.project.contains(filename) {
		return nil
	}
	snapshot := s.snapshot()
	if openURI, open := snapshot.uris[filename]; open && openURI == "" {
		return nil
	}
	// Saved dependencies can change without an LSP notification. Never
	// reuse a project result or analyze the buffer as a separate entrypoint.
	result, _ := analysis.AnalyzeWorkspace(ctx, s.project.root, s.project.entry, snapshot.files, nil)
	if result == nil {
		return nil
	}
	for filename, openURI := range snapshot.uris {
		if openURI != "" {
			continue
		}
		if _, used := result.Source(filename); used {
			// A saved copy cannot stand in for conflicting open buffers.
			return nil
		}
	}
	text, found := result.Source(filename)
	if !found {
		return nil
	}
	offset, ok := offsetAt(text, pos)
	if !ok {
		return nil
	}
	return s.referenceAt(result, snapshot, method, filename, offset, includeDeclaration)
}

func (s *server) referenceAt(result *analysis.Result, snapshot *referenceSnapshot, method, filename string, offset int, includeDeclaration bool) any {
	if result == nil {
		return nil
	}
	if method == "textDocument/references" {
		spans := result.References(filename, offset, includeDeclaration)
		return s.referenceLocations(result, snapshot, spans)
	}
	ref, found := result.Lookup(filename, offset)
	if !found {
		return nil
	}
	if method == "textDocument/hover" {
		if ref.Type == "" {
			return nil
		}
		return hover{Contents: markupContent{Kind: "plaintext", Value: ref.Type}}
	}
	span := ref.Declaration
	uri, text := s.referenceSource(result, snapshot, span.Path)
	if uri == "" {
		return nil
	}
	return locationAt(uri, text, span, 0, position{})
}

func (s *server) referenceLocations(result *analysis.Result, snapshot *referenceSnapshot, spans []analysis.Span) []location {
	locations := make([]location, 0, len(spans))
	var filename, uri, text string
	var previous int
	var pos position
	// Spans are ordered by path and offset, so scan each source only forward.
	for _, span := range spans {
		if span.Path != filename {
			filename = span.Path
			uri, text = s.referenceSource(result, snapshot, filename)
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

func (s *server) referenceSource(result *analysis.Result, snapshot *referenceSnapshot, filename string) (string, string) {
	uri := snapshot.uris[filename]
	if s.project != nil {
		if !s.project.contains(filename) {
			return "", ""
		}
		uri = (&url.URL{Scheme: "file", Path: filename}).String()
	}
	if uri == "" {
		return "", ""
	}
	text, found := result.Source(filename)
	if !found {
		return "", ""
	}
	return uri, text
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
