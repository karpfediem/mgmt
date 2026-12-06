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
	"context"
	"unicode/utf8"

	"github.com/purpleidea/mgmt/lang/core"
	"github.com/purpleidea/mgmt/lang/funcs/operators"
	"github.com/purpleidea/mgmt/lang/interfaces"
	"github.com/purpleidea/mgmt/lang/types"
)

// ValidateStaticGraph checks for a provable runtime failure in a scoped,
// type-unified program. Unlike Stmt.Graph, it does not construct functions or
// invoke their graph-building hooks. It follows demanded expressions from
// statement inputs and folds only a closed set of operations with shared,
// pure implementations.
func ValidateStaticGraph(ctx context.Context, stmt interfaces.Stmt) error {
	return (&staticGraph{ctx: ctx}).stmt(stmt)
}

type staticGraph struct {
	ctx  context.Context
	memo map[interfaces.Expr]staticValue
}

type staticValue struct {
	value types.Value // nil means unknown, not a language value
	err   error
}

func (g *staticGraph) stmt(stmt interfaces.Stmt) error {
	if err := g.ctx.Err(); err != nil {
		return err
	}
	switch s := stmt.(type) {
	case *StmtProg:
		// Imports, bindings, functions and classes aren't evaluated merely
		// because they're declared. Follow scoped uses and includes instead.
		for _, child := range s.Body {
			if err := g.stmt(child); err != nil {
				return err
			}
		}
	case *StmtInclude:
		// The compiler binds include arguments lazily into the copied body.
		return g.stmt(s.class.Body)
	case *StmtIf:
		cond := g.expr(s.Condition)
		if v, ok := cond.value.(*types.BoolValue); ok {
			if v.V {
				return g.stmt(s.ThenBranch)
			}
			return g.stmt(s.ElseBranch)
		}
		return cond.err
	case *StmtFor:
		return g.loop(s.Expr, s.Body)
	case *StmtForKV:
		return g.loop(s.Expr, s.Body)
	case *StmtRes:
		if line, err := s.checkGraphMeta(); err != nil {
			if line != nil {
				return interfaces.ErrorAt(err, &line.Textarea)
			}
			return interfaces.ErrorAt(err, &s.Textarea)
		}
		name := g.expr(s.Name)
		if name.err != nil {
			return name.err
		}
		if v, ok := name.value.(*types.ListValue); ok && len(v.V) == 0 {
			return nil
		}
		for _, contents := range s.Contents {
			var err error
			switch line := contents.(type) {
			case *StmtResField:
				err = g.guarded(line.Condition, line.Value)
			case *StmtResMeta:
				err = g.guarded(line.Condition, line.MetaExpr)
			case *StmtResEdge:
				err = g.guarded(line.Condition, line.EdgeHalf.Name)
			case *StmtResCollect:
				err = g.expr(line.Value).err
			}
			if err != nil {
				return err
			}
		}
	case *StmtEdge:
		for _, edge := range s.EdgeHalfList {
			if err := g.expr(edge.Name).err; err != nil {
				return err
			}
		}
	}
	return nil
}

func (g *staticGraph) guarded(condition, value interfaces.Expr) error {
	if condition == nil {
		return g.expr(value).err
	}
	cond := g.expr(condition)
	if v, ok := cond.value.(*types.BoolValue); ok && v.V {
		return g.expr(value).err
	}
	return cond.err
}

func (g *staticGraph) loop(input interfaces.Expr, body interfaces.Stmt) error {
	list := g.expr(input)
	switch v := list.value.(type) {
	case *types.ListValue:
		if len(v.V) > 0 {
			return g.stmt(body)
		}
	case *types.MapValue:
		if len(v.V) > 0 {
			return g.stmt(body)
		}
	}
	return list.err
}

func (g *staticGraph) expr(expr interfaces.Expr) staticValue {
	if err := g.ctx.Err(); err != nil {
		return staticValue{err: err}
	}
	switch x := expr.(type) {
	case *ExprBool:
		return staticValue{value: &types.BoolValue{V: x.V}}
	case *ExprInt:
		return staticValue{value: &types.IntValue{V: x.V}}
	case *ExprFloat:
		return staticValue{value: &types.FloatValue{V: x.V}}
	case *ExprStr:
		return staticValue{value: &types.StrValue{V: x.V}}
	case *ExprVar:
		target := x.scope.Variables[x.Name]
		if result, ok := g.memo[target]; ok {
			return result
		}
		result := g.expr(target)
		if g.memo == nil {
			g.memo = make(map[interfaces.Expr]staticValue)
		}
		g.memo[target] = result
		return result
	case *ExprTopLevel:
		return g.expr(x.Definition)
	case *ExprSingleton:
		return g.expr(x.Definition)
	case *ExprIterated:
		return g.expr(x.Definition)
	case *ExprBlock:
		return g.expr(x.Inner)
	case *ExprIf:
		cond := g.expr(x.Condition)
		if v, ok := cond.value.(*types.BoolValue); ok {
			if v.V {
				return g.expr(x.ThenBranch)
			}
			return g.expr(x.ElseBranch)
		}
		return cond
	case *ExprExcept:
		primary := g.expr(x.Expr)
		if primary.err != nil && interfaces.IsSentinelError(primary.err) {
			return g.expr(x.Except)
		}
		// Unknown isn't failure: the fallback may never be used.
		return primary
	case *ExprList:
		return g.list(x)
	case *ExprMap:
		return g.mapValue(x)
	case *ExprStruct:
		for _, field := range x.Fields {
			if v := g.expr(field.Value); v.err != nil {
				return v
			}
		}
	case *ExprCall:
		return g.call(x)
	}
	return staticValue{}
}

func (g *staticGraph) call(x *ExprCall) staticValue {
	fn, ok := trueCallee(x.expr).(*ExprFunc)
	if !ok || fn.function == nil {
		return staticValue{}
	}
	// Opaque graph functions and error receivers can change how argument
	// failures are used. Plain native calls propagate upstream errors even
	// though their output is unknown to this pass.
	if _, ok := fn.function.(interfaces.GraphFunc); ok {
		return staticValue{}
	}
	if _, ok := fn.function.(interfaces.ExceptableFunc); ok {
		return staticValue{}
	}
	var args [3]types.Value
	for i, arg := range x.Args {
		v := g.expr(arg)
		if v.err != nil {
			return v
		}
		if i < len(args) {
			args[i] = v.value
		}
	}

	// This dispatch is based on the resolved compiler intrinsic, not on
	// source identifiers, module names or function metadata.
	var v types.Value
	var err error
	switch fn.function.(type) {
	case *operators.OperatorFunc:
		if op, ok := args[0].(*types.StrValue); ok && len(x.Args) == 3 {
			v, err = operators.EvalArithmetic(op.V, args[1], args[2])
		}
	case *core.LookupFunc:
		v, err = staticLookup(args[0], args[1])
	}
	return staticValue{value: v, err: interfaces.ErrorAt(err, &x.Textarea)}
}

// Use the runtime collection primitives, but don't include the entire
// container in a diagnostic: shared values could make that arbitrarily
// larger than the source, even if an enclosing except catches the error.
func staticLookup(container, key types.Value) (types.Value, error) {
	switch v := container.(type) {
	case *types.ListValue:
		index, ok := key.(*types.IntValue)
		if !ok {
			break
		}
		if index.V < 0 {
			return nil, interfaces.Sentinelf("list index negative, got: %d", index.V)
		}
		if index.V >= int64(len(v.V)) {
			return nil, interfaces.Sentinelf("list index not present, got: %d, len is: %d", index.V, len(v.V))
		}
		result, _ := v.Lookup(int(index.V))
		return result, nil
	case *types.MapValue:
		if !staticScalar(key) {
			break
		}
		if result, ok := v.Lookup(key); ok {
			return result, nil
		}
		const keyLimit = 64 // bytes of source value shown before quoting
		if text, ok := key.(*types.StrValue); ok && len(text.V) > keyLimit {
			end := keyLimit
			for end > 0 && !utf8.RuneStart(text.V[end]) {
				end--
			}
			return nil, interfaces.Sentinelf("map key not present, want: %q...", text.V[:end])
		}
		return nil, interfaces.Sentinelf("map key not present, want: %v", key)
	}
	return nil, nil
}

// Only construct collections of known scalars. Nested collections are still
// checked for propagated errors, but not materialized as constant values.
func staticScalar(value types.Value) bool {
	switch value.(type) {
	case *types.BoolValue, *types.IntValue, *types.FloatValue, *types.StrValue:
		return true
	}
	return false
}

func (g *staticGraph) list(x *ExprList) staticValue {
	var list *types.ListValue
	if x.typ != nil {
		list = &types.ListValue{T: x.typ, V: make([]types.Value, 0, len(x.Elements))}
	}
	for _, item := range x.Elements {
		v := g.expr(item)
		if v.err != nil {
			return v
		}
		if list == nil || !staticScalar(v.value) {
			list = nil
			continue
		}
		list.V = append(list.V, v.value)
	}
	if list != nil {
		return staticValue{value: list}
	}
	return staticValue{}
}

func (g *staticGraph) mapValue(x *ExprMap) staticValue {
	var m *types.MapValue
	if x.typ != nil {
		m = types.NewMap(x.typ)
	}
	for _, item := range x.KVs {
		key := g.expr(item.Key)
		if key.err != nil {
			return key
		}
		val := g.expr(item.Val)
		if val.err != nil {
			return val
		}
		if m == nil || !staticScalar(key.value) || !staticScalar(val.value) || m.Set(key.value, val.value) != nil {
			m = nil
		}
	}
	if m != nil {
		return staticValue{value: m}
	}
	return staticValue{}
}
