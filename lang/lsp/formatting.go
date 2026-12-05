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
	"strings"

	"github.com/purpleidea/mgmt/lang/format"
	"github.com/purpleidea/mgmt/lang/format/astfmt"
	"github.com/purpleidea/mgmt/lang/parser"
)

func (s *server) formattingRequest(ctx context.Context, id, params json.RawMessage) error {
	var p struct {
		TextDocument struct {
			URI string `json:"uri"`
		} `json:"textDocument"`
	}
	if err := json.Unmarshal(params, &p); err != nil || p.TextDocument.URI == "" {
		return s.fail(id, codeInvalidParams, "Invalid params")
	}

	edits := []textEdit{}
	if doc, open := s.documents[p.TextDocument.URI]; open {
		// Use the same canonical style as mgmt fmt, independent of editor
		// indentation settings. FormatData checks the output before returning it.
		formatter := format.Formatter{
			LexParser:    parser.LexParseWithComments,
			ASTFormatter: astfmt.Format,
		}
		formatted, err := formatter.FormatData(ctx, strings.NewReader(doc.text))
		if err != nil {
			// Only the input parse returns a bare parser error. The formatter
			// wraps errors from reparsing its output, which are request failures.
			if _, invalid := err.(*parser.LexParseErr); !invalid {
				return s.fail(id, codeRequestFailed, "MCL formatting failed: "+err.Error())
			}
		} else if string(formatted) != doc.text {
			// The edit ends at the original buffer's EOF, not at the
			// formatter's synthetic newline or the end of the on-disk file.
			end := advancePosition(doc.text, 0, len(doc.text), position{})
			edits = []textEdit{{Range: sourceRange{End: end}, NewText: string(formatted)}}
		}
	}
	return writeFrame(s.out, response{JSONRPC: jsonRPCVersion, ID: id, Result: edits})
}
