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
// modules which link with it, contain a copy of their source code in
// the authoritative form) containing parts covered by the terms of any other
// license, the licensors of this program grant you additional permission to
// convey the resulting work. Furthermore, the licensors of this program grant
// you additional permission to update this
// additional permission if he deems it necessary to achieve the goals of this
// additional permission.
//
// SPDX-License-Identifier: GPL-3.0-or-later

package ast

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/purpleidea/mgmt/lang/funcs"
	"github.com/purpleidea/mgmt/lang/interfaces"
	"github.com/purpleidea/mgmt/lang/types"
	unificationUtil "github.com/purpleidea/mgmt/lang/unification/util"
)

// CheckStaticTypes advises about type constraints the compiler did not need
// to check in a successfully unified program: unused declarations that
// contradict their explicit type and class include argument fields that are
// missing or unused. A traversal failure is returned separately.
func CheckStaticTypes(ctx context.Context, program interfaces.Stmt) ([]error, error) {
	var byBinding map[interfaces.Expr]*includeArgument
	var arguments []*includeArgument
	var warnings []error
	annotations := annotationInference{ctx: ctx}
	if err := program.Apply(func(node interfaces.Node) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		switch x := node.(type) {
		case *StmtProg:
			if x.scope == nil { // not an instantiated body
				return nil
			}
			for _, stmt := range x.Body {
				bind, ok := stmt.(*StmtBind)
				if !ok || bind.Type == nil {
					continue
				}
				if warning := annotations.check(bind, x.scope.Variables[bind.Ident]); warning != nil {
					if err := ctx.Err(); err != nil {
						return err
					}
					warnings = append(warnings, warning)
				}
			}
		case *StmtInclude:
			if x.argScope == nil {
				return nil
			}
			for i, arg := range x.Args {
				// Include arguments are checked and written back by normal
				// unification, even if the class does not use them.
				typ, err := arg.Type()
				if err != nil || typ.Kind != types.KindStruct {
					continue
				}
				param := x.class.Args[i]
				contract := &includeArgument{include: x, index: i, parameter: param.Name, typ: typ}
				if param.Type == nil {
					contract.literal, _ = arg.(*ExprStruct)
				}
				if byBinding == nil {
					byBinding = make(map[interfaces.Expr]*includeArgument)
				}
				byBinding[x.argScope.Variables[param.Name]] = contract
				arguments = append(arguments, contract)
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if len(arguments) == 0 {
		return warnings, nil
	}

	if err := program.Apply(func(node interfaces.Node) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		switch x := node.(type) {
		case *ExprVar:
			if x.scope != nil {
				arg := byBinding[x.scope.Variables[x.Name]]
				if arg != nil && arg.literal != nil {
					arg.unprojected++
				}
			}
		case *ExprCall:
			observeIncludeField(x, byBinding)
		case *StmtClass:
			// A nested class can capture parameters in its definition
			// scope even if its body has not been instantiated.
			if x.scope != nil && len(x.scope.Chain) > 0 {
				for _, binding := range x.scope.Variables {
					if arg := byBinding[binding]; arg != nil {
						arg.captured = true
					}
				}
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	// A written include may occur in multiple instantiated class bodies.
	// Keep one advisory per message and source range, not per instance.
	type warningSite struct {
		file, message      string
		line, col          int
		endLine, endColumn int
	}
	var seen map[warningSite]struct{}
	add := func(warning error) {
		if warning == nil {
			return
		}
		if located, ok := warning.(*interfaces.SourceError); ok {
			area := located.Locations[0]
			if file := area.SourceFile().URI(); file != "" {
				line, col := area.Pos()
				endLine, endCol := area.End()
				site := warningSite{file, warning.Error(), line, col, endLine, endCol}
				if _, exists := seen[site]; exists {
					return
				}
				if seen == nil {
					seen = make(map[warningSite]struct{})
				}
				seen[site] = struct{}{}
			}
		}
		warnings = append(warnings, warning)
	}
	for _, arg := range arguments {
		add(arg.missingFieldsWarning())
		add(arg.unusedFieldsWarning())
	}
	return warnings, nil
}

type includeArgument struct {
	include   *StmtInclude
	index     int
	parameter string
	typ       *types.Type
	missing   map[string]*interfaces.Textarea

	literal     *ExprStruct
	read        map[string]bool
	unprojected int
	captured    bool
}

func observeIncludeField(call *ExprCall, byBinding map[interfaces.Expr]*includeArgument) {
	optional := call.Name == funcs.StructLookupOptionalFuncName
	if !optional && call.Name != funcs.StructLookupFuncName {
		return
	}
	variable, ok := trueCallee(call.Args[0]).(*ExprVar)
	if !ok || variable.scope == nil {
		return
	}
	argument := byBinding[variable.scope.Variables[variable.Name]]
	if argument == nil {
		return
	}
	// Both grammar productions supply a literal field argument. Apply
	// visits the receiver first, so account for its use as a projection.
	field := call.Args[1].(*ExprStr).V
	if argument.literal != nil {
		argument.unprojected--
		if argument.read == nil {
			argument.read = make(map[string]bool)
		}
		argument.read[field] = true
	}
	// Only the grammar's optional lookup removes the field requirement.
	// Ordinary lookup must pass Build even inside a runtime ExprExcept.
	if _, present := argument.typ.Map[field]; present || optional {
		return
	}
	if argument.missing == nil {
		argument.missing = make(map[string]*interfaces.Textarea)
	}
	if _, recorded := argument.missing[field]; !recorded {
		argument.missing[field] = call.SourceArea()
	}
}

func (arg *includeArgument) missingFieldsWarning() error {
	if len(arg.missing) == 0 {
		return nil
	}
	fields := slices.Sorted(maps.Keys(arg.missing))
	locations := make([]*interfaces.Textarea, 1, len(fields)+1)
	locations[0] = arg.include.SourceArea()
	if node, ok := arg.include.Args[arg.index].(interface{ SourceArea() *interfaces.Textarea }); ok && node.SourceArea().IsSet() {
		locations[0] = node.SourceArea()
	}
	for _, field := range fields {
		locations = append(locations, arg.missing[field])
	}
	noun := "fields"
	if len(fields) == 1 {
		noun = "field"
	}
	err := fmt.Errorf("include `%s` is missing %d inferred struct %s for `$%s`: %s", arg.include.Name, len(fields), noun, arg.parameter, strings.Join(fields, ", "))
	return interfaces.ErrorAt(err, locations...)
}

func (arg *includeArgument) unusedFieldsWarning() error {
	if arg.literal == nil || arg.unprojected != 0 || arg.captured {
		return nil
	}
	var fields []string
	var last *ExprStructField
	for _, field := range arg.literal.Fields {
		if !arg.read[field.Name] {
			fields = append(fields, field.Name)
			last = field
		}
	}
	if len(fields) == 0 {
		return nil
	}
	noun := "fields"
	area := *arg.literal.SourceArea()
	if len(fields) == 1 {
		noun = "field"
		if last.IsSet() {
			line, col := last.Pos()
			endLine, endCol := last.End()
			area.Locate(line, col, endLine, endCol)
		}
	} else {
		slices.Sort(fields)
	}
	err := fmt.Errorf("include `%s` supplies %d unused struct %s for `$%s`: %s", arg.include.Name, len(fields), noun, arg.parameter, strings.Join(fields, ", "))
	return interfaces.ErrorAt(err, &area, arg.include.class.SourceArea())
}

// annotationInference collects native declaration constraints for an isolated
// copy of just the scoped expressions we can infer without calling anything.
// Neither the parser's type stamps nor the normal solver's mutable state enter
// this copy. Scope aliases share a fresh ExprSingleton so Infer emits their
// constraints only once, even when both branches reach the same definition.
type annotationInference struct {
	ctx    context.Context
	copied map[interfaces.Expr]annotationExpr
}

type annotationExpr struct {
	expr  interfaces.Expr
	width int // bound on the expanded type inspected by the native solver
}

// A small source DAG can describe very large composite types. The advisory
// check skips such types rather than expanding them (ordinary compilation is
// unchanged).
const maxAnnotationTypeWidth = 4096

func (a *annotationInference) check(bind *StmtBind, target interfaces.Expr) error {
	proof := a.copy(target)
	if err := a.ctx.Err(); err != nil || proof.expr == nil {
		return err
	}
	check := *bind
	check.Value = proof.expr
	invariants, err := check.TypeCheck()
	if err == nil {
		for _, x := range invariants {
			if err = a.ctx.Err(); err != nil {
				return err
			}
			if err = unificationUtil.Unify(x.Expect, x.Actual); err != nil {
				break
			}
		}
	}
	if err != nil {
		err := fmt.Errorf("variable `$%s` is declared as %s: %w", bind.Ident, bind.Type, err)
		if located, ok := bind.Value.(interface{ SourceArea() *interfaces.Textarea }); ok && located.SourceArea().IsSet() {
			return interfaces.ErrorAt(err, located.SourceArea())
		}
		return interfaces.ErrorAt(err, bind.SourceArea())
	}
	return nil
}

func (a *annotationInference) copy(expr interfaces.Expr) annotationExpr {
	if a.ctx.Err() != nil {
		return annotationExpr{}
	}
	if x, ok := a.copied[expr]; ok {
		return x
	}
	x := a.copyUncached(expr)
	if x.width > maxAnnotationTypeWidth {
		x = annotationExpr{}
	}
	if a.copied == nil {
		a.copied = make(map[interfaces.Expr]annotationExpr)
	}
	a.copied[expr] = x
	return x
}

func (a *annotationInference) copyUncached(expr interfaces.Expr) annotationExpr {
	switch x := expr.(type) {
	case *ExprBool, *ExprInt, *ExprFloat, *ExprStr:
		return annotationExpr{expr, 1} // Infer only reads these immutable literals
	case *ExprVar:
		return a.copy(x.scope.Variables[x.Name])
	case *ExprTopLevel:
		return a.copy(x.Definition)
	case *ExprSingleton:
		child := a.copy(x.Definition)
		if child.expr != nil {
			return annotationExpr{&ExprSingleton{Definition: child.expr}, child.width}
		}
	case *ExprIterated:
		child := a.copy(x.Definition)
		if child.expr != nil {
			return annotationExpr{&ExprSingleton{Definition: child.expr}, child.width}
		}
	case *ExprIf:
		condition, yes, no := a.copy(x.Condition), a.copy(x.ThenBranch), a.copy(x.ElseBranch)
		if condition.expr != nil && yes.expr != nil && no.expr != nil {
			return annotationExpr{&ExprIf{Condition: condition.expr, ThenBranch: yes.expr, ElseBranch: no.expr},
				max(condition.width, yes.width, no.width)}
		}
	case *ExprExcept:
		primary, fallback := a.copy(x.Expr), a.copy(x.Except)
		if primary.expr != nil && fallback.expr != nil {
			return annotationExpr{&ExprExcept{Expr: primary.expr, Except: fallback.expr}, max(primary.width, fallback.width)}
		}
	case *ExprList:
		elements := make([]interfaces.Expr, len(x.Elements))
		width := 1
		for i, element := range x.Elements {
			child := a.copy(element)
			if child.expr == nil {
				return annotationExpr{}
			}
			elements[i] = child.expr
			width = max(width, child.width+1)
		}
		return annotationExpr{&ExprList{Elements: elements}, width}
	case *ExprMap:
		elements := make([]*ExprMapKV, len(x.KVs))
		keyWidth, valWidth := 0, 0
		for i, element := range x.KVs {
			key, val := a.copy(element.Key), a.copy(element.Val)
			if key.expr == nil || val.expr == nil {
				return annotationExpr{}
			}
			elements[i] = &ExprMapKV{Key: key.expr, Val: val.expr}
			keyWidth, valWidth = max(keyWidth, key.width), max(valWidth, val.width)
		}
		return annotationExpr{&ExprMap{KVs: elements}, 1 + keyWidth + valWidth}
	case *ExprStruct:
		fields := make([]*ExprStructField, len(x.Fields))
		width := 1
		for i, field := range x.Fields {
			child := a.copy(field.Value)
			width += child.width
			if child.expr == nil || width > maxAnnotationTypeWidth {
				return annotationExpr{}
			}
			fields[i] = &ExprStructField{Name: field.Name, Value: child.expr}
		}
		return annotationExpr{&ExprStruct{Fields: fields}, width}
	}
	return annotationExpr{} // calls and other opaque expressions
}
