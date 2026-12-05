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
	"encoding/json"
	"slices"

	"github.com/purpleidea/mgmt/lang/parser"
)

type semanticTokensClientCapabilities struct {
	Requests struct {
		Full json.RawMessage `json:"full"` // A boolean or an object with options.
	} `json:"requests"`
	TokenTypes     []string `json:"tokenTypes"`
	TokenModifiers []string `json:"tokenModifiers"`
	Formats        []string `json:"formats"`
}

type semanticTokensLegend struct {
	TokenTypes     []string `json:"tokenTypes"`
	TokenModifiers []string `json:"tokenModifiers"`
}

type semanticTokensOptions struct {
	Legend semanticTokensLegend `json:"legend"`
	Full   bool                 `json:"full"`

	typeIndexes  map[string]uint32
	modifierBits map[string]uint32
}

func negotiateSemanticTokens(client *semanticTokensClientCapabilities) *semanticTokensOptions {
	if client == nil || !slices.Contains(client.Formats, "relative") {
		return nil
	}
	if full := client.Requests.Full; len(full) == 0 || full[0] != '{' && string(full) != "true" {
		return nil
	}

	options := &semanticTokensOptions{
		Full:         true,
		typeIndexes:  make(map[string]uint32),
		modifierBits: make(map[string]uint32),
	}
	for _, kind := range []string{
		"namespace", "type", "class", "parameter", "variable", "property", "function",
		"keyword", "comment", "string", "number", "operator",
	} {
		if slices.Contains(client.TokenTypes, kind) {
			options.typeIndexes[kind] = uint32(len(options.Legend.TokenTypes))
			options.Legend.TokenTypes = append(options.Legend.TokenTypes, kind)
		}
	}
	if len(options.Legend.TokenTypes) == 0 {
		return nil
	}
	options.Legend.TokenModifiers = []string{}
	for _, modifier := range []string{"declaration", "definition"} {
		if slices.Contains(client.TokenModifiers, modifier) {
			options.modifierBits[modifier] = 1 << len(options.Legend.TokenModifiers)
			options.Legend.TokenModifiers = append(options.Legend.TokenModifiers, modifier)
		}
	}
	return options
}

func (s *server) semanticTokensRequest(id, params json.RawMessage) error {
	if s.semanticTokens == nil {
		return s.fail(id, codeMethodNotFound, "Method not found")
	}
	var p struct {
		TextDocument struct {
			URI string `json:"uri"`
		} `json:"textDocument"`
	}
	if err := json.Unmarshal(params, &p); err != nil || p.TextDocument.URI == "" {
		return s.fail(id, codeInvalidParams, "Invalid params")
	}
	data := s.documents[p.TextDocument.URI].semanticData
	if data == nil {
		data = []uint32{} // LSP requires an array, even when clearing tokens.
	}
	result := struct {
		Data []uint32 `json:"data"`
	}{Data: data}
	return writeFrame(s.out, response{JSONRPC: jsonRPCVersion, ID: id, Result: result})
}

// encode walks the ordered compiler spans and the gaps between them once.
// Keep the text cursor separate from the last emitted token start: LSP deltas
// are start-relative, whereas conversion advances from the end of each span.
func (options *semanticTokensOptions) encode(text string, tokens []parser.TokenSpan) []uint32 {
	var data []uint32
	var cursor, previous position
	var offset int
	appendSegment := func(start position, length int, kind, modifiers uint32) {
		if length == 0 {
			return
		}
		line := start.Line - previous.Line
		character := start.Character
		if line == 0 {
			character -= previous.Character
		}
		data = append(data, uint32(line), uint32(character), uint32(length), kind, modifiers)
		previous = start
	}
	for _, token := range tokens {
		kind, ok := options.typeIndexes[token.Type]
		if !ok {
			continue
		}
		var modifiers uint32
		for _, modifier := range token.Modifiers {
			modifiers |= options.modifierBits[modifier]
		}
		cursor = advancePosition(text, offset, token.Start, cursor)
		start := cursor
		for i, r := range text[token.Start:token.End] {
			if r != '\r' && r != '\n' {
				cursor.Character += utf16Width(r)
				continue
			}
			appendSegment(start, cursor.Character-start.Character, kind, modifiers)
			if r == '\r' || token.Start+i == 0 || text[token.Start+i-1] != '\r' {
				cursor.Line++ // CRLF counts as one line break.
			}
			cursor.Character = 0
			start = cursor
		}
		appendSegment(start, cursor.Character-start.Character, kind, modifiers)
		offset = token.End
	}
	return data
}
