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
	"strconv"

	"github.com/purpleidea/mgmt/lang/parser"
)

type semanticTokensClientCapabilities struct {
	Requests struct {
		Full  json.RawMessage `json:"full"` // A boolean or an object with options.
		Range json.RawMessage `json:"range"`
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
	Full   any                  `json:"full,omitempty"` // true or semanticTokensFullOptions
	Range  bool                 `json:"range,omitempty"`

	typeIndexes  map[string]uint32
	modifierBits map[string]uint32
}

type semanticTokensFullOptions struct {
	Delta bool `json:"delta"`
}

func negotiateSemanticTokens(client *semanticTokensClientCapabilities) *semanticTokensOptions {
	if client == nil || !slices.Contains(client.Formats, "relative") {
		return nil
	}
	rangeSupported := semanticTokenRequestSupported(client.Requests.Range)
	fullSupported := semanticTokenRequestSupported(client.Requests.Full)
	if !rangeSupported && !fullSupported {
		return nil
	}

	options := &semanticTokensOptions{
		Range:        rangeSupported,
		typeIndexes:  make(map[string]uint32),
		modifierBits: make(map[string]uint32),
	}
	if fullSupported {
		options.Full = true
		var full semanticTokensFullOptions
		if client.Requests.Full[0] == '{' && json.Unmarshal(client.Requests.Full, &full) == nil && full.Delta {
			options.Full = full
		}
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

func semanticTokenRequestSupported(request json.RawMessage) bool {
	return len(request) > 0 && (request[0] == '{' || string(request) == "true")
}

type semanticTokenResult struct {
	ResultID string   `json:"resultId,omitempty"`
	Data     []uint32 `json:"data"`
}

type semanticTokenDocument struct {
	data   []uint32
	last   semanticTokenResult
	served bool // Whether data is the last full-document result.
}

func (doc *semanticTokenDocument) update(data []uint32) {
	// A client only needs the result it last received. Keep it until the
	// next full-document response, even across intervening document changes.
	doc.served = doc.last.ResultID != "" && slices.Equal(doc.last.Data, data)
	if doc.served {
		doc.data = doc.last.Data
	} else {
		doc.data = data
	}
}

type semanticTokenEdit struct {
	Start       int      `json:"start"`
	DeleteCount int      `json:"deleteCount"`
	Data        []uint32 `json:"data,omitempty"`
}

type semanticTokenDelta struct {
	ResultID string              `json:"resultId"`
	Edits    []semanticTokenEdit `json:"edits"`
}

func (s *server) semanticTokensRequest(method string, id, params json.RawMessage) error {
	options := s.semanticTokens
	rangeRequest := method == "textDocument/semanticTokens/range"
	deltaRequest := method == "textDocument/semanticTokens/full/delta"
	if options == nil || rangeRequest && !options.Range || !rangeRequest && options.Full == nil {
		return s.fail(id, codeMethodNotFound, "Method not found")
	}
	_, deltaSupported := options.Full.(semanticTokensFullOptions)
	if deltaRequest && !deltaSupported {
		return s.fail(id, codeMethodNotFound, "Method not found")
	}
	var p struct {
		TextDocument struct {
			URI string `json:"uri"`
		} `json:"textDocument"`
		Range            *sourceRange `json:"range"`
		PreviousResultID *string      `json:"previousResultId"`
	}
	if err := json.Unmarshal(params, &p); err != nil || p.TextDocument.URI == "" ||
		rangeRequest && (p.Range == nil || !validSemanticRange(*p.Range)) ||
		deltaRequest && p.PreviousResultID == nil {
		return s.fail(id, codeInvalidParams, "Invalid params")
	}
	doc, open := s.documents[p.TextDocument.URI]
	full := semanticTokenResult{Data: doc.semantic.data}
	if full.Data == nil {
		full.Data = []uint32{} // LSP requires an array, even when clearing tokens.
	}
	var result any
	switch {
	case rangeRequest:
		full.Data = semanticDataInRange(full.Data, *p.Range)
	case deltaSupported && open:
		previous := doc.semantic.last
		if !doc.semantic.served {
			s.semanticTokenSequence++ // Never reuse a result ID across documents or reopen.
			doc.semantic.last = semanticTokenResult{
				ResultID: strconv.FormatUint(s.semanticTokenSequence, 10),
				Data:     doc.semantic.data,
			}
			doc.semantic.served = true
			s.documents[p.TextDocument.URI] = doc
		}
		full.ResultID = doc.semantic.last.ResultID
		if deltaRequest && previous.ResultID != "" && previous.ResultID == *p.PreviousResultID {
			edits := []semanticTokenEdit{}
			if *p.PreviousResultID != full.ResultID {
				edits = semanticTokenEdits(previous.Data, full.Data)
			}
			result = semanticTokenDelta{ResultID: full.ResultID, Edits: edits}
		}
	}
	if result == nil {
		result = full
	}
	return writeFrame(s.out, response{JSONRPC: jsonRPCVersion, ID: id, Result: result})
}

// Edit the integer array, not the token tuples. An insertion or movement can
// leave all but one field of a changed token identical.
func semanticTokenEdits(previous, current []uint32) []semanticTokenEdit {
	start := 0
	for start < len(previous) && start < len(current) && previous[start] == current[start] {
		start++
	}
	oldEnd, newEnd := len(previous), len(current)
	if start == oldEnd && start == newEnd {
		return []semanticTokenEdit{}
	}
	for oldEnd > start && newEnd > start && previous[oldEnd-1] == current[newEnd-1] {
		oldEnd--
		newEnd--
	}
	return []semanticTokenEdit{{Start: start, DeleteCount: oldEnd - start, Data: current[start:newEnd]}}
}

func semanticPositionBefore(a, b position) bool {
	return a.Line < b.Line || a.Line == b.Line && a.Character < b.Character
}

func validSemanticRange(r sourceRange) bool {
	return r.Start.Line >= 0 && r.Start.Character >= 0 && r.End.Line >= 0 && r.End.Character >= 0 &&
		!semanticPositionBefore(r.End, r.Start)
}

func semanticDataInRange(data []uint32, r sourceRange) []uint32 {
	if r.Start == r.End {
		return []uint32{}
	}
	first, end := -1, len(data)
	var start, firstStart position
	for i := 0; i < len(data); i += 5 {
		if data[i] == 0 {
			start.Character += int(data[i+1])
		} else {
			start.Line += int(data[i])
			start.Character = int(data[i+1])
		}
		if !semanticPositionBefore(start, r.End) {
			end = i
			break
		}
		// Include whole tokens overlapping either end of the range.
		tokenEnd := position{Line: start.Line, Character: start.Character + int(data[i+2])}
		if first < 0 && semanticPositionBefore(r.Start, tokenEnd) {
			first, firstStart = i, start
		}
	}
	if first < 0 {
		return []uint32{}
	}
	ranged := data[first:end]
	// Subsequent tokens are still relative to each other. Only the first
	// token needs rebasing to the document origin, not to the range start.
	line, character := uint32(firstStart.Line), uint32(firstStart.Character)
	if ranged[0] != line || ranged[1] != character {
		ranged = slices.Clone(ranged)
		ranged[0], ranged[1] = line, character
	}
	return ranged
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
