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
	"errors"
	"fmt"
	"io"
	"math"
	"path"
	"strings"

	"github.com/purpleidea/mgmt/lang/interfaces"
	"github.com/purpleidea/mgmt/lang/parser"
)

type position struct {
	Line      int `json:"line"`
	Character int `json:"character"`
}

type sourceRange struct {
	Start position `json:"start"`
	End   position `json:"end"`
}

type diagnostic struct {
	Range    sourceRange `json:"range"`
	Severity int         `json:"severity"`
	Source   string      `json:"source"`
	Message  string      `json:"message"`
}

func analyzeInput(filename, text string, semantic bool) ([]diagnostic, []parser.TokenSpan) {
	if path.Base(filename) == interfaces.MetadataFilename {
		return nil, nil // YAML is a compiler input, not an MCL source buffer.
	}
	tokens, err := parseDocument(text, semantic)
	if err == nil {
		return nil, tokens
	}

	var d diagnostic
	d.Source = "mgmt"
	d.Severity = 1 // DiagnosticSeverity.Error.
	var parseErr *parser.LexParseErr
	if !errors.As(err, &parseErr) {
		d.Message = err.Error()
		return []diagnostic{d}, tokens
	}
	row, col := parseErr.ErrorPos()
	if parseErr.Err == parser.ErrParseError && strings.HasPrefix(parseErr.Str, "syntax error: unexpected $end") {
		// Nex drops the final frame's coordinates before yacc reports EOF.
		// Use the original document's end, not the parser's synthetic LF.
		row = math.MaxInt
	}
	d.Range = parserRange(text, row, col)
	if len(parseErr.Str) > 1024 {
		// Some lexer errors include the offending token, which can fill
		// the entire document (for instance an overflowing integer).
		d.Message = parseErr.Err.Error()
	} else {
		d.Message = parseErr.Error()
	}
	return []diagnostic{d}, tokens
}

func parseDocument(text string, semantic bool) (tokens []parser.TokenSpan, err error) {
	// Keep an unexpected parser panic from taking down the editor session.
	// This recovery surrounds only the upstream parser invocation.
	defer func() {
		if failure := recover(); failure != nil {
			err = fmt.Errorf("MCL parser failed: %v", failure)
		}
	}()

	// Both calls only build an AST. They do not initialize the language
	// runtime, resolve imports, read from the URI, or execute the document.
	if semantic {
		_, tokens, err = parser.LexParseWithSemanticTokens(text)
		return tokens, err
	}

	var in io.Reader = strings.NewReader(text)
	if len(text) > 0 && text[len(text)-1] != '\n' {
		// LexParse expects a final LF. Do not copy the document to add one.
		in = io.MultiReader(in, strings.NewReader("\n"))
	}
	// No token collection is needed when the client has not requested it.
	_, err = parser.LexParse(in)
	return nil, err
}

// parserRange converts nex's LF-delimited, rune-based coordinates to LSP's
// UTF-16 positions. The parser supplies a point, so highlight the rune at that
// point, or use an empty range at a line ending or EOF. Keep the document's
// original line endings so carriage returns rejected by MCL are diagnosed.
func parserRange(text string, targetRow, targetCol int) sourceRange {
	var pos position
	row, col := 0, 0
	for offset, r := range text {
		if row == targetRow && (col >= targetCol || r == '\n') {
			end := pos
			if r != '\r' && r != '\n' {
				end.Character += utf16Width(r)
			}
			return sourceRange{Start: pos, End: end}
		}
		switch r {
		case '\n':
			row++
			col = 0
			pos = position{Line: pos.Line + 1}
		case '\r':
			col++
			if offset+1 == len(text) || text[offset+1] != '\n' {
				pos = position{Line: pos.Line + 1}
			}
		default:
			col++
			pos.Character += utf16Width(r)
		}
	}
	return sourceRange{Start: pos, End: pos}
}

func utf16Width(r rune) int {
	if r > '\uffff' {
		return 2
	}
	return 1
}
