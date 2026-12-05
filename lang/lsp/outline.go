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
// additional permission.

package lsp

import (
	"context"
	"encoding/json"
	"path/filepath"

	"github.com/purpleidea/mgmt/lang/interfaces"
	"github.com/purpleidea/mgmt/lang/parser"
)

type documentSymbol struct {
	Name           string           `json:"name"`
	Kind           int              `json:"kind"`
	Range          sourceRange      `json:"range"`
	SelectionRange sourceRange      `json:"selectionRange"`
	Children       []documentSymbol `json:"children,omitempty"`
}

type symbolInformation struct {
	Name          string   `json:"name"`
	Kind          int      `json:"kind"`
	Location      location `json:"location"`
	ContainerName string   `json:"containerName,omitempty"`
}

func (s *server) documentSymbolRequest(ctx context.Context, id, params json.RawMessage) error {
	var p struct {
		TextDocument struct {
			URI string `json:"uri"`
		} `json:"textDocument"`
	}
	if err := json.Unmarshal(params, &p); err != nil || p.TextDocument.URI == "" {
		return s.fail(id, codeInvalidParams, "Invalid params")
	}
	uri := p.TextDocument.URI
	text := s.outlineSource(ctx, uri)
	var symbols []parser.OutlineSymbol
	if text != "" && len(text) <= workspaceMaxSourceSize {
		symbols = parser.Outline(text)
	}
	encoder := outlineEncoder{text: text}
	var result any
	if s.hierarchicalDocumentSymbols {
		result = encoder.hierarchical(symbols)
	} else {
		result = encoder.flat([]symbolInformation{}, symbols, uri, "")
	}
	return writeFrame(s.out, response{JSONRPC: jsonRPCVersion, ID: id, Result: result})
}

func (s *server) outlineSource(ctx context.Context, uri string) string {
	if doc, open := s.documents[uri]; open {
		if filepath.Base(doc.path) == interfaces.MetadataFilename {
			return ""
		}
		return doc.text
	}
	filename := documentPath(uri)
	if filename == "" {
		return ""
	}
	if workspace := s.forwardWorkspace(ctx, filename); workspace != nil {
		defer workspace.close()
		if file := workspace.read(filename); file != nil {
			return file.text
		}
	}
	return ""
}

func outlineSymbolKind(kind parser.OutlineKind) int {
	// SymbolKind.Class, Function, Variable and Object, respectively.
	switch kind {
	case parser.OutlineClass:
		return 5
	case parser.OutlineFunction:
		return 12
	case parser.OutlineVariable:
		return 13
	case parser.OutlineResource:
		return 19
	}
	panic("unhandled outline symbol kind")
}

// The grammar emits source-ordered symbols. Walk their ranges in order so
// nested declarations share one scan of the original text to count UTF-16.
type outlineEncoder struct {
	text   string
	offset int
	pos    position
}

func (e *outlineEncoder) at(offset int) position {
	e.pos = advancePosition(e.text, e.offset, offset, e.pos)
	e.offset = offset
	return e.pos
}

func (e *outlineEncoder) selection(symbol parser.OutlineSymbol) sourceRange {
	return sourceRange{Start: e.at(symbol.SelectionStart), End: e.at(symbol.SelectionEnd)}
}

func (e *outlineEncoder) hierarchical(symbols []parser.OutlineSymbol) []documentSymbol {
	out := make([]documentSymbol, 0, len(symbols))
	for _, symbol := range symbols {
		start := e.at(symbol.Start)
		selection := e.selection(symbol)
		var children []documentSymbol
		if len(symbol.Children) != 0 {
			children = e.hierarchical(symbol.Children)
		}
		out = append(out, documentSymbol{
			Name: symbol.Name, Kind: outlineSymbolKind(symbol.Kind),
			Range: sourceRange{Start: start, End: e.at(symbol.End)}, SelectionRange: selection, Children: children,
		})
	}
	return out
}

func (e *outlineEncoder) flat(out []symbolInformation, symbols []parser.OutlineSymbol, uri, container string) []symbolInformation {
	for _, symbol := range symbols {
		out = append(out, symbolInformation{
			Name: symbol.Name, Kind: outlineSymbolKind(symbol.Kind),
			Location: location{URI: uri, Range: e.selection(symbol)}, ContainerName: container,
		})
		out = e.flat(out, symbol.Children, uri, symbol.Name)
	}
	return out
}
