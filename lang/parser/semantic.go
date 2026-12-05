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
// the authoritative form) containing parts of any other code, the licensors
// of this program grant you additional permission to convey the resulting
// work. Furthermore, the licensors of this program grant the original
// author, James Shubin, additional permission to update this additional
// permission if he deems it necessary to achieve the goals of this additional
// permission.

package parser

import (
	"sort"
	"strings"

	"github.com/purpleidea/mgmt/lang/interfaces"
	"github.com/purpleidea/mgmt/lang/interpolate"
)

func (c *tokenCollector) atOrAfter(row, col int) int {
	return sort.Search(len(c.spans), func(i int) bool {
		span := c.spans[i]
		return span.row > row || span.row == row && span.col >= col
	})
}

func (c *tokenCollector) at(row, col int) *TokenSpan {
	i := c.atOrAfter(row, col)
	if i < len(c.spans) && c.spans[i].row == row && c.spans[i].col == col {
		return &c.spans[i]
	}
	return nil
}

func (s *TokenSpan) classify(role, modifier string) {
	s.Type = role
	s.Modifiers = nil
	if modifier != "" {
		s.Modifiers = []string{modifier}
	}
}

// semanticRole marks a terminal by its starting position.
func semanticRole(y yyLexer, token yySymType, role, modifier string) {
	if lp := cast(y); lp.tokens != nil && lp.outline == nil {
		if span := lp.tokens.at(token.row, token.col); span != nil {
			span.classify(role, modifier)
		}
	}
}

// ResourceMetaSpan identifies the namespace and key of a parsed Meta:key
// resource field. Offsets are measured in bytes, with exclusive ends.
type ResourceMetaSpan struct {
	NamespaceStart, NamespaceEnd int
	KeyStart, KeyEnd             int
	Property                     string
}

type resourceMetaCollector struct {
	source string
	cursor sourceCursor
	spans  []ResourceMetaSpan
}

func editorResourceMeta(y yyLexer, namespace, key yySymType) {
	c := cast(y).metaFields
	if c == nil {
		return
	}
	// Resource body productions reduce in source order. The terminals
	// here are identifiers, so their spelling also gives their byte width.
	start := c.cursor.advance(c.source, namespace.row, namespace.col)
	keyStart := c.cursor.advance(c.source, key.row, key.col)
	c.spans = append(c.spans, ResourceMetaSpan{
		NamespaceStart: start, NamespaceEnd: start + len(namespace.str),
		KeyStart: keyStart, KeyEnd: keyStart + len(key.str),
		Property: key.str,
	})
}

// semanticName marks the last identifier of a potentially qualified name.
// The production carries the end of that identifier, which is always ASCII.
// Earlier components are marked as namespaces by the qualifier productions.
func semanticName(y yyLexer, name yySymType, role, modifier string) {
	if lp := cast(y); lp.tokens != nil && lp.outline == nil {
		i := lp.tokens.atOrAfter(name.endRow, name.endCol)
		if i > 0 {
			lp.tokens.spans[i-1].classify(role, modifier)
		}
	}
}

// Only expression literals are interpolated, not e.g. quoted import paths.
// Offset each hole from the original opening quote, keeping any escapes and
// line breaks exactly as written.
func semanticInterpolation(y yyLexer, literal yySymType) {
	lp := cast(y)
	if lp.tokens == nil || lp.outline != nil || strings.IndexByte(literal.str, '$') < 0 {
		return
	}
	span := lp.tokens.at(literal.row, literal.col)
	if span == nil {
		return
	}
	base := span.Start + 1
	content := lp.tokens.source[base : span.End-1]
	_ = interpolate.VisitVariableSpans(content, func(start, end int) {
		name := content[start:end]
		for {
			part, rest, qualified := strings.Cut(name, interfaces.ModuleSep)
			role := "variable"
			if qualified {
				role = "namespace"
			}
			lp.holes = append(lp.holes, TokenSpan{
				Start: base + start,
				End:   base + start + len(part),
				Type:  role,
			})
			if !qualified {
				break
			}
			start += len(part) + len(interfaces.ModuleSep)
			name = rest
		}
	})
}

func (lp *lexParseAST) semanticSpans() []TokenSpan {
	spans := lp.tokens.spans
	holes := lp.holes
	out := spans[:0]
	if len(holes) > 0 {
		// Each hole contributes itself and at most one extra string span.
		out = make([]TokenSpan, 0, len(spans)+2*len(holes))
	}
	for _, span := range spans {
		if span.Type == "" {
			continue
		}
		for len(holes) > 0 && holes[0].Start < span.End {
			hole := holes[0]
			holes = holes[1:]
			if span.Start < hole.Start {
				prefix := span
				prefix.End = hole.Start
				out = append(out, prefix)
			}
			out = append(out, hole)
			span.Start = hole.End
		}
		if span.Start < span.End {
			out = append(out, span)
		}
	}
	return out
}
