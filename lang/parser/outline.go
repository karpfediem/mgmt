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

package parser

import (
	"strings"

	"github.com/purpleidea/mgmt/lang/ast"
	"github.com/purpleidea/mgmt/lang/interfaces"
)

// OutlineKind identifies the syntax of a declaration in a source outline.
type OutlineKind uint8

const (
	OutlineVariable OutlineKind = iota
	OutlineFunction
	OutlineClass
	OutlineResource
)

// OutlineSymbol represents a written declaration. Ranges are half-open byte
// offsets into the original source; Children are ordered by source location.
type OutlineSymbol struct {
	Name                         string
	Kind                         OutlineKind
	Start, End                   int
	SelectionStart, SelectionEnd int
	Children                     []OutlineSymbol
}

// Outline parses a document without initializing the AST or resolving imports.
// Only declarations still present after statement recovery are returned. If
// parsing stops inside an unfinished block, complete top-level statements are
// still available. No closing tokens are synthesized for unfinished statements.
func Outline(source string) []OutlineSymbol {
	outline := &outlineCollector{ends: make(map[interfaces.Stmt]int)}
	lp := &lexParseAST{tokens: &tokenCollector{source: source}, outline: outline}
	_ = runLexParse(editorInput(source), lp)
	if outline.root == nil {
		return nil
	}
	return outline.symbols(nil, outline.root, lp.tokens)
}

type outlineCollector struct {
	root *ast.StmtProg
	ends map[interfaces.Stmt]int
}

func (o *outlineCollector) accept(tokens *tokenCollector, previous, next *ast.StmtProg, stmt interfaces.Stmt, newline yySymType) {
	if previous == o.root {
		o.root = next
	}
	switch stmt.(type) {
	case *ast.StmtBind, *ast.StmtFunc, *ast.StmtClass, *ast.StmtRes:
		// Use the last terminal of the reduced statement. The AST's end
		// can be the first token of its final nonterminal, and its columns
		// need not account for a Unicode literal's width.
		i := tokens.atOrAfter(newline.row, newline.col) - 1
		if tokens.spans[i].terminal == COMMENT {
			i--
		}
		o.ends[stmt] = tokens.spans[i].End
	}
}

func (o *outlineCollector) symbols(out []OutlineSymbol, stmt interfaces.Stmt, tokens *tokenCollector) []OutlineSymbol {
	var name string
	var kind OutlineKind
	var area, nameArea *interfaces.Textarea
	var body interfaces.Stmt
	switch node := stmt.(type) {
	case *ast.StmtProg:
		for _, child := range node.Body {
			out = o.symbols(out, child, tokens)
		}
		return out
	case *ast.StmtIf:
		return o.symbols(o.symbols(out, node.ThenBranch, tokens), node.ElseBranch, tokens)
	case *ast.StmtFor:
		return o.symbols(out, node.Body, tokens)
	case *ast.StmtForKV:
		return o.symbols(out, node.Body, tokens)
	case *ast.StmtBind:
		name, kind, area = node.Ident, OutlineVariable, &node.Textarea
	case *ast.StmtFunc:
		name, kind, area, nameArea = node.Name, OutlineFunction, &node.Textarea, node.NameTextarea
	case *ast.StmtClass:
		name, kind, area, nameArea, body = node.Name, OutlineClass, &node.Textarea, node.NameTextarea, node.Body
	case *ast.StmtRes:
		name, kind, area = node.Kind, OutlineResource, &node.Textarea
	default:
		return out
	}
	end, written := o.ends[stmt]
	if !written {
		return out // for example, the synthetic resource in a panic statement
	}
	start := tokens.atOrAfter(area.Pos())
	first, last := start, start
	switch kind {
	case OutlineVariable:
		first, last = start+1, start+1 // The dollar is a separate terminal.
	case OutlineResource:
		// A colon_identifier consists of identifiers separated by colons.
		last = first + 2*strings.Count(name, interfaces.ClassSep)
		if stmt.(*ast.StmtRes).Collect {
			start-- // The inner resource begins after the collect keyword.
		}
	default:
		first = tokens.atOrAfter(nameArea.Pos())
		last = tokens.atOrAfter(nameArea.End()) - 1
	}
	return append(out, OutlineSymbol{
		Name: name, Kind: kind,
		Start: tokens.spans[start].Start, End: end,
		SelectionStart: tokens.spans[first].Start, SelectionEnd: tokens.spans[last].End,
		Children: o.symbols(nil, body, tokens),
	})
}
