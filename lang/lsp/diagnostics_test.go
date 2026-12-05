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
	"strings"
	"testing"
)

func TestSyntaxDiagnosticsPositions(t *testing.T) {
	tests := []struct {
		name string
		text string
		want sourceRange
		msg  string
	}{
		{
			name: "astral rune spans two code units",
			text: "$x = \"é\" 😀\n",
			want: sourceRange{Start: position{0, 9}, End: position{0, 11}},
			msg:  "unrecognized",
		},
		{
			name: "invalid token before valid collect remains a diagnostic",
			text: "@\ncollect cloud:bucket \"disk\" {}",
			want: sourceRange{Start: position{0, 0}, End: position{0, 1}},
			msg:  "unrecognized",
		},
		{
			name: "columns reset after CRLF",
			text: "# 😀\r\n$x = \"😀\" @",
			want: sourceRange{Start: position{1, 10}, End: position{1, 11}},
			msg:  "unrecognized",
		},
		{
			name: "diagnose carriage return at end of line",
			text: "$x = 1\r\n",
			want: sourceRange{Start: position{0, 6}, End: position{0, 6}},
			msg:  "carriage return",
		},
		{
			name: "bare CR within a string is an LSP line break",
			text: "$x = \"a\rb\" @",
			want: sourceRange{Start: position{1, 3}, End: position{1, 4}},
			msg:  "unrecognized",
		},
		{
			name: "EOF in an unterminated block",
			text: "if true {\n\t$x = \"😀\"\n",
			want: sourceRange{Start: position{2, 0}, End: position{2, 0}},
			msg:  "syntax error",
		},
		{
			name: "synthetic newline does not extend the document",
			text: "$x =",
			want: sourceRange{Start: position{0, 4}, End: position{0, 4}},
			msg:  "syntax error",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, semantic := range []bool{false, true} {
				got, _, _ := analyzeInput("", tt.text, semantic)
				if len(got) != 1 || got[0].Range != tt.want || !strings.Contains(got[0].Message, tt.msg) {
					t.Fatalf("semantic=%t: got %+v, want %q at %+v", semantic, got, tt.msg, tt.want)
				}
			}
		})
	}
}
