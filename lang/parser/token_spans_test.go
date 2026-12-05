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
	"testing"
)

type expectedLexicalSpan struct {
	text string
	role string
}

func checkLexicalSpans(t *testing.T, source string, want []expectedLexicalSpan) []TokenSpan {
	t.Helper()

	collector := &tokenCollector{source: source}
	lexer := NewLexerWithInit(strings.NewReader(source), func(y *Lexer) {
		y.parseResult = &lexParseAST{tokens: collector}
	})
	var lval yySymType
	for lexer.Lex(&lval) != 0 {
	}

	got := collector.spans
	if len(got) != len(want) {
		t.Fatalf("got %d spans, want %d: %+v", len(got), len(want), got)
	}
	end := 0
	for i, span := range got {
		if span.Start < end || span.Start >= span.End || span.End > len(source) {
			t.Fatalf("span %d out of order or bounds: %d:%d (previous end %d)", i, span.Start, span.End, end)
		}
		end = span.End
		observed := expectedLexicalSpan{source[span.Start:span.End], span.Type}
		if observed != want[i] {
			t.Errorf("span %d: got %+v, want %+v", i, observed, want[i])
		}
	}
	return got
}

func TestLexicalTokenSpanVocabulary(t *testing.T) {
	const source = "\tfor forkv forkv9 collect collection func struct bool str int float map variant true false -12 -3.5 => <= and or not in $name"
	checkLexicalSpans(t, source, []expectedLexicalSpan{
		{"for", "keyword"},
		{"forkv", "keyword"},
		{"forkv9", ""},
		{"collect", "keyword"},
		{"collection", ""},
		{"func", "keyword"},
		{"struct", "keyword"},
		{"bool", "type"},
		{"str", "type"},
		{"int", "type"},
		{"float", "type"},
		{"map", "type"},
		{"variant", "type"},
		{"true", "keyword"},
		{"false", "keyword"},
		{"-12", "number"},
		{"-3.5", "number"},
		{"=>", "operator"},
		{"<=", "operator"},
		{"and", "operator"},
		{"or", "operator"},
		{"not", "operator"},
		{"in", "operator"},
		{"$", "operator"},
		{"name", ""},
	})
}

func TestLexicalTokenSpansRecoverAfterUnterminatedString(t *testing.T) {
	const source = "\t\"😺\nβ\" + @ \xff # λ\n\"unclosed\n$next = 42 # trailing 😺"
	spans := checkLexicalSpans(t, source, []expectedLexicalSpan{
		{"\"😺\nβ\"", "string"},
		{"+", "operator"},
		{"@", ""},
		{"\xff", ""},
		{"# λ", "comment"},
		{"\n", ""},
		{"\"", ""},
		{"unclosed", ""},
		{"\n", ""},
		{"$", "operator"},
		{"next", ""},
		{"=", "operator"},
		{"42", "number"},
		{"# trailing 😺", "comment"},
	})
	if span := spans[1]; span.Start != len("\t\"😺\nβ\" ") || span.row != 1 || span.col != 3 {
		t.Errorf("operator after multiline string has wrong byte/rune position: %+v", span)
	}
	if span := spans[len(spans)-1]; span.End != len(source) {
		t.Errorf("comment at EOF ends at %d, want %d", span.End, len(source))
	}
}
