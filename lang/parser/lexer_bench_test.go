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

package parser

import (
	"bytes"
	"os"
	"testing"
)

// BenchmarkProvisionerLexer consumes the production lexer through EOF, including
// token actions and comment collection, without timing file I/O or yacc parsing.
func BenchmarkProvisionerLexer(b *testing.B) {
	source, err := os.ReadFile("../core/embedded/provisioner/main.mcl")
	if err != nil {
		b.Fatal(err)
	}
	b.SetBytes(int64(len(source)))
	b.ReportAllocs()
	var tokens int
	for b.Loop() {
		lp := &lexParseAST{}
		lexer := NewLexerWithInit(bytes.NewReader(source), func(l *Lexer) { l.parseResult = lp })
		var value yySymType
		tokens = 0
		for lexer.Lex(&value) != 0 {
			tokens++
		}
		if lp.lexerErr != nil {
			b.Fatal(lp.lexerErr)
		}
	}
	b.ReportMetric(float64(tokens), "tokens/op")
}
