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

package ast

import (
	"strings"

	"github.com/purpleidea/mgmt/lang/interfaces"
)

// ImportedNames enumerates the members that a scoped program received under
// alias. Inherited bindings in imported files are not separate module exports.
func (obj *StmtProg) ImportedNames(alias string) (variables, functions, classes []string) {
	if obj.scope == nil {
		return nil, nil, nil
	}
	prefix := alias + interfaces.ModuleSep
	for key, value := range obj.scope.Variables {
		if name, ok := strings.CutPrefix(key, prefix); ok && obj.scope.Variables[name] != value {
			variables = append(variables, name)
		}
	}
	for key, value := range obj.scope.Functions {
		if name, ok := strings.CutPrefix(key, prefix); ok && obj.scope.Functions[name] != value {
			functions = append(functions, name)
		}
	}
	for key, value := range obj.scope.Classes {
		if name, ok := strings.CutPrefix(key, prefix); ok && obj.scope.Classes[name] != value {
			classes = append(classes, name)
		}
	}
	return variables, functions, classes
}

// ImportedClassLocation returns the written declaration selected for a class
// export. The caller must translate it using the same snapshot as the scope.
func (obj *StmtProg) ImportedClassLocation(alias, name string) *interfaces.Textarea {
	if obj.scope == nil {
		return nil
	}
	class, _ := obj.scope.Classes[alias+interfaces.ModuleSep+name].(*StmtClass)
	if class == nil {
		return nil
	}
	return class.NameTextarea
}
