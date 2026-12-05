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
// the original author, James Shubin, additional permission to update
// this additional permission if he deems it necessary to achieve the goals of this
// additional permission.

package analysis

import (
	"slices"
	"testing"

	"github.com/purpleidea/mgmt/lang/ast"
	"github.com/purpleidea/mgmt/lang/interfaces"
)

func TestReferencesAmbiguousObservations(t *testing.T) {
	const path = "/snapshot/main.mcl"
	known, other, unknown := &ast.ExprStr{}, &ast.ExprStr{}, &ast.ExprStr{}
	decl := Span{Path: path, Start: 1, End: 6}
	ambiguous := Span{Path: path, Start: 30, End: 36}
	reliable := Span{Path: path, Start: 45, End: 51}

	for _, tc := range []struct {
		name   string
		target interfaces.Expr
	}{
		{"different declaration", other},
		{"no source declaration", unknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			trace := newBindingTrace(nil, nil)
			trace.declarations[known] = declaration{span: decl, tokenStart: 0}
			trace.declarations[other] = declaration{span: Span{Path: path, Start: 16, End: 21}, tokenStart: 15}

			// Two compiled copies of one written use can contribute different
			// binding observations. A later agreement must not erase a conflict.
			trace.bindings = []binding{{ambiguous, known}, {ambiguous, tc.target}, {ambiguous, known}, {reliable, known}}
			result := trace.result(nil)

			if ref, ok := result.Lookup(path, ambiguous.Start); !ok || ref.Declaration != (Span{}) {
				t.Errorf("Lookup on ambiguous use = %+v, %t; want a use with no unique declaration", ref, ok)
			}
			if got := result.References(path, ambiguous.Start, true); len(got) != 0 {
				t.Errorf("References on ambiguous use = %v; want no spans", got)
			}
			want := []Span{decl, reliable}
			if got := result.References(path, decl.Start, true); !slices.Equal(got, want) {
				t.Errorf("References on declaration = %v; want %v", got, want)
			}
		})
	}
}

func TestNativeRegistryBindingAmbiguity(t *testing.T) {
	const path = "/snapshot/main.mcl"
	shared := Span{Path: path, Start: 20, End: 30}
	unique := Span{Path: path, Start: 40, End: 50}
	native, embedded, unknown := &ast.ExprStr{}, &ast.ExprStr{}, &ast.ExprStr{}
	for _, other := range []*ast.ExprStr{embedded, unknown} {
		trace := newBindingTrace(nil, nil)
		trace.registry.recordBinding(native, "module.call", false)
		trace.registry.recordBinding(embedded, "module.call", true)
		trace.bindings = []binding{{shared, native}, {shared, other}, {shared, native}, {unique, native}}
		result := trace.result(nil)
		if got, ok := result.Lookup(path, shared.Start); !ok || got.Registry != "" || got.Embedded {
			t.Errorf("conflicting compiler instances = %+v, %t; want no native provenance", got, ok)
		}
		if got, ok := result.Lookup(path, unique.Start); !ok || got.Registry != "module.call" || got.Embedded {
			t.Errorf("unambiguous compiler binding = %+v, %t; want native module.call", got, ok)
		}
	}
}
