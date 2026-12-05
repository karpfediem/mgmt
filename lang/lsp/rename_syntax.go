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
	"strings"
	"unicode/utf8"

	"github.com/purpleidea/mgmt/lang/analysis"
	"github.com/purpleidea/mgmt/lang/ast"
	"github.com/purpleidea/mgmt/lang/interfaces"
	"github.com/purpleidea/mgmt/lang/parser"
)

func (p *renamePlan) checkSyntax(ctx context.Context, files map[string]bool, edited map[analysis.Span]bool, newName string) error {
	sources := p.workspace.sources
	text := sources[p.target.Path]
	program, declarationTokens, err := parser.LexParseWithSemanticTokens(text)
	if err != nil {
		return errRenameIncomplete
	}
	var kind string
	for _, token := range declarationTokens {
		if token.Start == p.target.Start && token.End == p.target.End && len(token.Modifiers) > 0 {
			kind = token.Type
			break
		}
	}
	switch kind {
	case "parameter":
		kind = "variable"
	case "variable", "function", "class":
	default:
		return errRenameUnresolved
	}
	if kind == "variable" && newName != "" && newName != p.oldName && strings.Contains(text, newName) &&
		renameBinderCollision(program, text, p.target.Start, newName) {
		return errRenameCollision
	}

	// The compiler can defer class bodies until they are instantiated. Check
	// syntax in files that can see the renamed binding, and reject potential
	// uses that never acquired a binding in any of the discovered programs.
	// Use the parser's roles, including interpolation, not a string search
	// for identifiers in comments, plain strings, or other namespaces.
	covered := make(map[string]map[int]bool) // terminal byte offset -> is ambiguous
	for _, result := range p.results {
		if result == nil {
			continue
		}
		for use, binding := range result.BindingUses() {
			if !files[use.Path] {
				continue
			}
			name, old := renameNameSpan(sources, use, p.oldName)
			if old && edited[name] && binding.Declaration != p.target {
				return errRenameUnresolved // the same edited token has a different binding in this program
			}
			if !old {
				if newName == "" {
					continue
				}
				if _, ok := renameNameSpan(sources, use, newName); !ok {
					continue
				}
			}
			ends := covered[use.Path]
			if ends == nil {
				ends = make(map[int]bool)
				covered[use.Path] = ends
			}
			ends[use.End] = ends[use.End] || binding.Ambiguous
		}
	}
	for path := range files {
		if ctx.Err() != nil {
			return errRenameIncomplete
		}
		text, found := sources[path]
		if !found {
			return errRenameIncomplete
		}
		if !strings.Contains(text, p.oldName) && (newName == "" || !strings.Contains(text, newName)) {
			continue
		}
		tokens := declarationTokens
		if path != p.target.Path {
			_, tokens, err = parser.LexParseWithSemanticTokens(text)
			if err != nil {
				return errRenameIncomplete
			}
		}
		for _, token := range tokens {
			if token.Type != kind || len(token.Modifiers) != 0 {
				continue
			}
			name := text[token.Start:token.End]
			if name != p.oldName && name != newName {
				continue
			}
			if ambiguous, indexed := covered[path][token.End]; !indexed || ambiguous {
				return errRenameUnresolved
			}
		}
	}
	return nil
}

// A class, function, or loop can currently install two parameter bindings of
// the same name without a scope error. Check these binder groups explicitly,
// including the case where neither of the duplicate parameters would be used.
func renameBinderCollision(program interfaces.Stmt, text string, nameStart int, newName string) bool {
	start := len(strings.TrimRight(text[:nameStart], " \t"))
	if start == 0 || text[start-1] != '$' {
		return false
	}
	start--
	row := strings.Count(text[:start], "\n")
	col := utf8.RuneCountInString(text[strings.LastIndexByte(text[:start], '\n')+1 : start])
	atTarget := func(area *interfaces.Textarea) bool {
		r, c := area.Pos()
		return area.IsSet() && r == row && c == col
	}
	argsCollide := func(args []*interfaces.Arg) bool {
		var target, other bool
		for _, arg := range args {
			if atTarget(&arg.Textarea) {
				target = true
			} else if arg.Name == newName {
				other = true
			}
		}
		return target && other
	}
	pairCollides := func(first, second string, firstArea, secondArea *interfaces.Textarea) bool {
		return second == newName && atTarget(firstArea) || first == newName && atTarget(secondArea)
	}
	return program.Apply(func(node interfaces.Node) error {
		var collision bool
		switch node := node.(type) {
		case *ast.ExprFunc:
			collision = argsCollide(node.Args)
		case *ast.StmtClass:
			collision = argsCollide(node.Args)
		case *ast.StmtFor:
			collision = pairCollides(node.Index, node.Value, &node.IndexTextarea, &node.ValueTextarea)
		case *ast.StmtForKV:
			collision = pairCollides(node.Key, node.Val, &node.KeyTextarea, &node.ValTextarea)
		}
		if collision {
			return errRenameCollision
		}
		return nil
	}) == errRenameCollision
}
