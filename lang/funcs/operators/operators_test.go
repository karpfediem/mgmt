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

package operators_test

import (
	"context"
	"testing"

	"github.com/purpleidea/mgmt/lang/funcs/operators"
	"github.com/purpleidea/mgmt/lang/types"
)

func TestArithmeticCallsSupportWrappedValues(t *testing.T) {
	type wrappedInt struct{ *types.IntValue }
	type wrappedFloat struct{ *types.FloatValue }
	for _, tc := range []struct {
		name, op, sig  string
		lhs, rhs, want types.Value
	}{
		{
			name: "integer addition",
			op:   "+",
			sig:  "func(op str, a int, b int) int",
			lhs:  wrappedInt{&types.IntValue{V: 19}},
			rhs:  &types.IntValue{V: 23},
			want: &types.IntValue{V: 42},
		},
		{
			name: "float division",
			op:   "/",
			sig:  "func(op str, a float, b float) float",
			lhs:  &types.FloatValue{V: 9},
			rhs:  wrappedFloat{&types.FloatValue{V: 3}},
			want: &types.FloatValue{V: 3},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fn := &operators.OperatorFunc{}
			if _, err := fn.Build(types.NewType(tc.sig)); err != nil {
				t.Fatal(err)
			}
			got, err := fn.Call(context.Background(), []types.Value{&types.StrValue{V: tc.op}, tc.lhs, tc.rhs})
			if err != nil {
				t.Fatal(err)
			}
			if err := tc.want.Cmp(got); err != nil {
				t.Errorf("result = %v, want %v: %v", got, tc.want, err)
			}
		})
	}
}
