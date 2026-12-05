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
	"strings"
	"unicode/utf8"
)

// TokenSpan is a semantic token in the original source. Start and End are
// half-open byte offsets, and Type and Modifiers use LSP names.
type TokenSpan struct {
	Start, End int
	Type       string
	Modifiers  []string

	row, col int // Nex rune coordinates, shared with the parser's semantic values.
	terminal int
}

type tokenCollector struct {
	source string
	spans  []TokenSpan
	cursor sourceCursor
}

type sourceCursor struct {
	// Positions arrive in source order. Keep the last match so the
	// next conversion does not need to rescan the prefix.
	row, col, offset int
}

// Lex presents the generated scanner's terminals to yacc, optionally
// collecting them for clients that need source spans. The comment action
// uses the same collector without passing comments through yacc.
func (yylex *Lexer) Lex(lval *yySymType) int {
	terminal := yylex.lex(lval)
	if terminal != 0 {
		yylex.recordToken(terminal)
	}
	return terminal
}

func (yylex *Lexer) recordToken(terminal int) {
	if lp, ok := yylex.parseResult.(*lexParseAST); ok && lp.tokens != nil {
		lp.tokens.record(terminal, yylex.Line(), yylex.Column(), yylex.Text())
	}
}

func (c *sourceCursor) advance(source string, row, col int) int {
	for c.row < row {
		c.offset += strings.IndexByte(source[c.offset:], '\n') + 1
		c.row++
		c.col = 0
	}
	for c.col < col {
		_, size := utf8.DecodeRuneInString(source[c.offset:])
		c.offset += size
		c.col++
	}

	return c.offset
}

func (c *tokenCollector) record(terminal, row, col int, matched string) {
	start := c.cursor.advance(c.source, row, col)
	if start == len(c.source) {
		return // A synthetic final newline has no span in the original text.
	}
	end := start + len(matched)
	if !strings.HasPrefix(c.source[start:], matched) {
		// Nex builds matched text from runes. An ill-formed source byte
		// becomes U+FFFD in that text; count its original width instead.
		end = start
		for range matched {
			_, size := utf8.DecodeRuneInString(c.source[end:])
			end += size
		}
	}

	c.spans = append(c.spans, TokenSpan{
		Start: start, End: end, Type: lexicalTokenType(terminal),
		row: row, col: col, terminal: terminal,
	})
}

// Lexical roles are based on the terminals the compiler matched, never on a
// token's spelling. The parser can refine contextual terminals (for example,
// a keyword allowed as a qualified identifier).
func lexicalTokenType(terminal int) string {
	switch terminal {
	case COMMENT:
		return "comment"
	case STRING:
		return "string"
	case INTEGER, FLOAT:
		return "number"
	case BOOL_IDENTIFIER, STR_IDENTIFIER, INT_IDENTIFIER, FLOAT_IDENTIFIER,
		MAP_IDENTIFIER, VARIANT_IDENTIFIER:
		return "type"
	case BOOL, IF, ELSE, FOR, FORKV, FUNC_IDENTIFIER, STRUCT_IDENTIFIER,
		CLASS_IDENTIFIER, INCLUDE_IDENTIFIER, IMPORT_IDENTIFIER, AS_IDENTIFIER,
		COLLECT_IDENTIFIER, PANIC_IDENTIFIER:
		return "keyword"
	case EQUALS, DOLLAR, ELVIS, EXCEPT, ROCKET, ARROW, DOT, COLON,
		PLUS, MINUS, MULTIPLY, DIVIDE, EQ, NEQ, LT, GT, LTE, GTE, AND, OR, NOT, IN:
		return "operator"
	default: // Plain identifiers, delimiters, line breaks and lexical errors.
		return ""
	}
}
