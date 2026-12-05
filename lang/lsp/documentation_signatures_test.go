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
	"slices"
	"testing"

	"github.com/purpleidea/mgmt/lang/funcs"
	"github.com/purpleidea/mgmt/lang/interfaces"
	"github.com/purpleidea/mgmt/lang/types"
)

func TestNativeFunctionSignatures(t *testing.T) {
	registry := funcs.Map()
	for _, tc := range []struct {
		name string
		want []string
	}{
		{"len", []string{"func(str) int", "func([]?1) int", "func(map{?1: ?2}) int"}},
		{"panic", []string{"func(x bool) bool", "func(x str) bool"}},
		{"panic_debug", []string{"func(x bool, err str) bool"}},
		{"math.mod", []string{"func(int, int) int", "func(float, float) float"}},
		{"math.fortytwo", []string{"func() float", "func() int"}},
		{"map.keys", []string{"func(x map{?1: ?2}) []?1"}},
		{"datetime.now", []string{"func() int"}},
		{"golang/strings.join", []string{"func(elems []str, sep str) str"}},
		{"fmt.printf", nil}, // its type depends on the call site
	} {
		t.Run(tc.name, func(t *testing.T) {
			constructor := registry[tc.name]
			if constructor == nil {
				t.Fatalf("%s is not registered", tc.name)
			}
			if got := nativeFunctionSignatures(tc.name, constructor); !slices.Equal(got, tc.want) {
				t.Errorf("signatures = %q; want %q", got, tc.want)
			}
		})
	}
}

func TestNativeOverloadChecks(t *testing.T) {
	for _, tc := range []struct {
		name, allowed, disallowed string
	}{
		{"len", "func(map{str: int}) int", "func(int) int"},
		{"panic", "func(str) bool", "func(int) bool"},
		{"math.mod", "func(float, float) float", "func(int, float) float"},
		{"math.fortytwo", "func() float", "func() str"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fn, err := funcs.Lookup(tc.name)
			if err != nil {
				t.Fatal(err)
			}
			f := fn.(interfaces.BuildableFunc)
			if _, err := f.Build(types.NewType(tc.allowed)); err != nil {
				t.Errorf("rejects %s: %v", tc.allowed, err)
			}
			if _, err := f.Build(types.NewType(tc.disallowed)); err == nil {
				t.Errorf("accepts invalid type %s", tc.disallowed)
			}
		})
	}
}
