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

package ast_test

import (
	"os"
	"testing"

	"github.com/purpleidea/mgmt/lang/interfaces"
	"github.com/purpleidea/mgmt/lang/interpolate"
	"github.com/purpleidea/mgmt/lang/parser"
	"github.com/purpleidea/mgmt/pgraph"
)

func provisionerOrderingAST(t testing.TB) interfaces.Stmt {
	t.Helper()
	const path = "../core/embedded/provisioner/main.mcl"
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	program, err := parser.LexParse(f)
	if err != nil {
		t.Fatal(err)
	}
	data := &interfaces.Data{Source: &interfaces.SourceFile{Path: path}, StrInterpolater: interpolate.StrInterpolate, Logf: t.Logf}
	if err := program.Init(data); err != nil {
		t.Fatal(err)
	}
	expanded, err := program.Interpolate()
	if err != nil {
		t.Fatal(err)
	}
	return expanded
}

// BenchmarkProvisionerOrdering builds the scope dependency graph for the
// expanded provisioner module. Parsing, interpolation, sorting, and type
// checking are outside the timed loop.
func BenchmarkProvisionerOrdering(b *testing.B) {
	program := provisionerOrderingAST(b)
	var graph *pgraph.Graph
	var err error
	b.ReportAllocs()
	for b.Loop() {
		graph, err = pgraph.NewGraph("ordering")
		if err != nil {
			b.Fatal(err)
		}
		_, err = program.Ordering(graph, nil)
		if err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(graph.NumVertices()), "vertices/op")
	b.ReportMetric(float64(graph.NumEdges()), "edges/op")
}
