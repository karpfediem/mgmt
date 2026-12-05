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
	"path/filepath"

	"github.com/purpleidea/mgmt/lang/interfaces"
)

type sourcePoint struct {
	path  string
	start int
}

// SystemImportAt reports the canonical module name of a successfully
// resolved native import whose statement starts at byteOffset. A resolver
// or filesystem import never has native provenance.
func (r *Result) SystemImportAt(path string, byteOffset int) (string, bool) {
	name := r.systemImports[sourcePoint{filepath.Clean(path), byteOffset}]
	return name, name != ""
}

type registryIdentity struct {
	name     string
	embedded bool
}

type registryTrace struct {
	bindings map[interfaces.Node]registryIdentity
	aliases  map[interfaces.Node]interfaces.Node
	imports  map[sourcePoint]string
}

func (r *registryTrace) recordBinding(target interfaces.Node, name string, embedded bool) {
	if r.bindings == nil {
		r.bindings = make(map[interfaces.Node]registryIdentity)
	}
	r.bindings[target] = registryIdentity{name, embedded}
}

func (r *registryTrace) recordAlias(target, original interfaces.Node) {
	if r.aliases == nil {
		r.aliases = make(map[interfaces.Node]interfaces.Node)
	}
	r.aliases[target] = original
}

func (r *registryTrace) lookup(target interfaces.Node) registryIdentity {
	for target != nil {
		if identity, found := r.bindings[target]; found {
			return identity
		}
		target = r.aliases[target]
	}
	return registryIdentity{}
}

func (t *bindingTrace) recordImport(location *interfaces.Textarea, name string, native bool) {
	_, path, start, ok := t.start(location)
	if !ok {
		return
	}
	imports := t.registry.imports
	if imports == nil {
		imports = make(map[sourcePoint]string)
		t.registry.imports = imports
	}
	point := sourcePoint{path, start}
	if previous, exists := imports[point]; !native || exists && previous != name {
		// If compiler copies disagree, neither choice is safe to advertise.
		name = ""
	}
	imports[point] = name
}
