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
	"maps"
	"slices"

	"github.com/purpleidea/mgmt/lang/funcs/multi"
	"github.com/purpleidea/mgmt/lang/funcs/simple"
	"github.com/purpleidea/mgmt/lang/interfaces"
	"github.com/purpleidea/mgmt/lang/types"
)

// nativeFunctionSignatures reads the compiler's type metadata without building
// a function, inferring from invented arguments, or calling its implementation.
func nativeFunctionSignatures(name string, constructor func() interfaces.Func) []string {
	var typ *types.Type
	switch s, m := simple.RegisteredFuncs[name], multi.RegisteredFuncs[name]; {
	case s != nil:
		if len(s.Types) != 0 {
			return slices.Clone(s.Types)
		}
		typ = s.T
	case m != nil:
		if len(m.Implementations) != 0 {
			return slices.Sorted(maps.Keys(m.Implementations))
		}
		typ = m.T
	default:
		fn := constructor()
		if _, ok := fn.(interfaces.InferableFunc); ok {
			// These functions use call-site types or values to determine their
			// signature. Info may carry a placeholder rather than a callable form.
			return nil
		}
		typ = fn.Info().Sig
	}
	if typ == nil || typ.Kind != types.KindFunc || typ.Out == nil {
		return nil
	}
	return []string{typ.String()}
}
