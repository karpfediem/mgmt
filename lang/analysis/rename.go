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

package analysis

import (
	"iter"
	"path/filepath"
)

// BindingUse records the written declaration of a use. A use with no written
// declaration may refer to a builtin. Ambiguous means compiler copies of the
// same use did not all agree on a single written declaration.
type BindingUse struct {
	Declaration Span
	Ambiguous   bool
}

// BindingAt finds the source span of a use or declaration at byteOffset and
// the written declaration it denotes. An indexed, unresolved use has a zero
// declaration; a declaration is its own target.
func (r *Result) BindingAt(path string, byteOffset int) (use, target Span, found bool) {
	path = filepath.Clean(path)
	if occurrence, ok := r.useAt(path, byteOffset); ok {
		return Span{Path: path, Start: occurrence.start, End: occurrence.end}, occurrence.reference.Declaration, true
	}
	for span, start := range r.declarations {
		if span.Path == path && start <= byteOffset && byteOffset < span.End {
			return span, span, true
		}
	}
	return Span{}, Span{}, false
}

// BindingUses iterates over all written uses and their compiler bindings.
func (r *Result) BindingUses() iter.Seq2[Span, BindingUse] {
	return func(yield func(Span, BindingUse) bool) {
		for path, uses := range r.uses {
			for _, use := range uses {
				if !yield(Span{Path: path, Start: use.start, End: use.end}, BindingUse{use.reference.Declaration, use.ambiguous}) {
					return
				}
			}
		}
	}
}

// HasDeclaration reports whether the compiler indexed this written declaration.
func (r *Result) HasDeclaration(span Span) bool {
	_, found := r.declarations[span]
	return found
}
