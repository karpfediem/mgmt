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
// with embedded mcl code and modules (and that the embedded mcl code, and
// modules which link with this program, contain a copy of their source code in
// the authoritative form) containing parts covered by the terms of any other
// license, the licensors of this program grant you additional permission to
// convey the resulting work. Furthermore, the licensors of this program grant
// additional permission if he deems it necessary to achieve the goals of this
// additional permission.

package parser

import (
	"strings"
	"testing"
)

func TestCompletionResourceContexts(t *testing.T) {
	for _, tc := range []struct {
		name, text, kind, replace, delim string
		meta, variables, edgeKind       bool
	}{
		{name: "body key", text: `file "x" { ^ }`, kind: "file"},
		{name: "namespace", text: `file "x" { Me^ta : hidden => true, }`, kind: "file", replace: "Meta", delim: ":"},
		{name: "aggregate", text: `file "x" { Me^ta => struct{}, }`, kind: "file", replace: "Meta", delim: "=>"},
		{name: "member", text: `file "x" { Meta:^`, kind: "file", meta: true},
		{name: "collect member", text: `collect remote:done "é😀" { Meta : hi^dden => true, }`, kind: "remote:done", replace: "hidden", meta: true},
		{name: "unknown namespace", text: `file "x" { Before:^`},
		{name: "lowercase namespace", text: `file "x" { meta:^`},
		{name: "resource kind namespace", text: `collect remote:do^`, replace: "do"},
		{name: "reference namespace", text: `file "x" { Before => Remote:Do^`, replace: "Do", variables: false, edgeKind: true},
		{name: "meta value", text: `file "x" { Meta:hidden => ^`, variables: true},
		{name: "conditional meta value", text: `file "x" { Meta:hidden => true ?: ^`, variables: true},
		{name: "nested struct key", text: `file "x" { content => struct{ ^ }, }`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before, after, _ := strings.Cut(tc.text, "^")
			source := before + after
			ctx := CompletionAt(source, len(before))
			if ctx.FieldKind != tc.kind || ctx.MetaProperty != tc.meta || ctx.FieldDelimiter != tc.delim ||
				ctx.Variables != tc.variables || ctx.CapitalizedKind != tc.edgeKind {
				t.Fatalf("unexpected resource completion context: %+v", ctx)
			}
			if ctx.Start > len(before) || ctx.End < len(before) || source[ctx.Start:ctx.End] != tc.replace {
				t.Fatalf("wrong replacement at %d: %+v", len(before), ctx)
			}
		})
	}
}
