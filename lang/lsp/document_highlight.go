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
)

const (
	highlightRead  = 2
	highlightWrite = 3
)

type documentHighlight struct {
	Range sourceRange `json:"range"`
	Kind  int         `json:"kind"`
}

func (s *server) documentHighlightRequest(ctx context.Context, id, params json.RawMessage) error {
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
	result, failure := s.documentHighlights(ctx, p.TextDocument.URI, position{*p.Position.Line, *p.Position.Character})
	if failure != nil {
		return s.fail(id, failure.Code, failure.Message)
	}
	if result == nil {
		result = []documentHighlight{}
	}
	return writeFrame(s.out, response{JSONRPC: jsonRPCVersion, ID: id, Result: result})
}

func (s *server) documentHighlights(ctx context.Context, uri string, cursor position) ([]documentHighlight, *responseError) {
	filename := documentPath(uri)
	if filename == "" || s.snapshot().ambiguous[filename] {
		return nil, nil
	}
	g := s.forwardWorkspace(ctx, filename)
	if g == nil {
		return nil, nil
	}
	defer g.close()

	file := g.read(filename)
	if g.incomplete || g.oversized[filename] {
		return nil, &responseError{Code: codeRequestFailed, Message: "Workspace analysis limit exceeded"}
	}
	if file == nil {
		return nil, nil
	}
	offset, ok := offsetAt(file.text, cursor)
	if !ok {
		return nil, nil
	}

	// Only load the edited program's forward dependencies. Other programs
	// that import the same binding cannot add ranges to this document.
	entry := g.metadataEntry(filename)
	g.visit(entry, nil, 0)
	if g.incomplete {
		return nil, &responseError{Code: codeRequestFailed, Message: "Workspace analysis limit exceeded"}
	}
	result, _ := g.compiler().DocumentBindings(ctx, entry)
	if result == nil {
		return nil, nil
	}

	var highlights []documentHighlight
	var previous int
	var pos position
	for span, declaration := range result.DocumentOccurrences(filename, offset) {
		kind := highlightRead
		if declaration {
			kind = highlightWrite
		}
		rng := locationAt("", file.text, span, previous, pos).Range
		highlights = append(highlights, documentHighlight{Range: rng, Kind: kind})
		previous, pos = span.Start, rng.Start
	}
	return highlights, nil
}
