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
// the authoritative form) containing parts of any other code, the licensors
// of this program grant you additional permission to convey the resulting
// work. Furthermore, the licensors of this program grant the original
// author, James Shubin, additional permission to update this additional
// permission if he deems it necessary to achieve the goals of this
// additional permission.

package parser

import (
	"strings"
	"testing"
)

func TestSemanticRoles(t *testing.T) {
	const source = `import "pkg/${untouched}" as pkg
class outer:child($item str) {}
include pkg.child("use") as included
func render($input struct{host str}, $apply func($arg str) str) str {
	$apply($input->host)
}
$lambda = func($value str) { $value }
$data = collect.res()
$lookup = pkg.map($data)
$value = struct{host => "some", flag => true}
collect region:system:thing $lookup {
	label => true ?: "flag",
	Meta:noop => true,
	Before => Region:System:Thing["two"],
}
region:system:thing "two" {
	Meta:export => true,
}
Region:System:Thing["two"].sender -> Other:Thing["three"].receiver
for $i, $v in ["a"] {
	$clone = $v
}
$r = render($value)
panic("message")`
	tree, spans, err := LexParseWithSemanticTokens(source)
	if err != nil || tree == nil {
		t.Fatalf("cannot parse semantic-role fixture: %v", err)
	}
	assertSemanticRoles(t, source, spans, []semanticExpectation{
		{`"pkg/${untouched}"`, `"pkg/${untouched}"`, "namespace", ""},
		{`as pkg`, "pkg", "namespace", "declaration"},
		{"outer:child", "outer", "namespace", ""},
		{"outer:child", "child", "class", "definition"},
		{"$item str", "item", "parameter", "declaration"},
		{`include pkg.child`, "child", "class", ""},
		{"as included", "included", "class", "declaration"},
		{"func render", "render", "function", "definition"},
		{"$input struct", "input", "parameter", "declaration"},
		{"struct{host str}", "struct", "type", ""},
		{"struct{host str}", "host", "property", "declaration"},
		{"func($arg", "func", "type", ""},
		{"func($arg", "arg", "parameter", "declaration"},
		{"$apply($input", "apply", "variable", ""},
		{"$input->host", "host", "property", ""},
		{"= func($value", "func", "keyword", ""},
		{"$value str", "value", "parameter", "declaration"},
		{"$data =", "data", "variable", "declaration"},
		{"collect.res()", "collect", "namespace", ""},
		{"collect.res()", "res", "function", ""},
		{"pkg.map($data)", "pkg", "namespace", ""},
		{"pkg.map($data)", "map", "function", ""},
		{"pkg.map($data)", "data", "variable", ""},
		{"struct{host =>", "host", "property", ""},
		{"collect region:system:thing", "collect", "keyword", ""},
		{"collect region:system:thing", "region", "namespace", ""},
		{"collect region:system:thing", "system", "namespace", ""},
		{"collect region:system:thing", "thing", "class", ""},
		{"label =>", "label", "property", ""},
		{"Meta:noop", "Meta", "namespace", ""},
		{"Meta:noop", "noop", "property", ""},
		{"Before =>", "Before", "property", ""},
		{"Before => Region:System:Thing", "Region", "namespace", ""},
		{"Before => Region:System:Thing", "System", "namespace", ""},
		{"Before => Region:System:Thing", "Thing", "class", ""},
		{`region:system:thing "two"`, "thing", "class", ""},
		{"Meta:export", "export", "property", ""},
		{`Other:Thing["three"]`, "Thing", "class", ""},
		{".sender", "sender", "property", ""},
		{".receiver", "receiver", "property", ""},
		{"$i, $v in", "i", "variable", "declaration"},
		{"$i, $v in", "v", "variable", "declaration"},
		{"= render($value)", "render", "function", ""},
		{"panic(", "panic", "function", ""},
	})
}

func TestSemanticTokensWithInterpolation(t *testing.T) {
	const source = `$s = "π ${pkg.value} \${literal}
🦊 ${other} \\${tail}"`
	_, spans, err := LexParseWithSemanticTokens(source)
	if err != nil {
		t.Fatal(err)
	}
	assertSemanticRoles(t, source, spans, []semanticExpectation{
		{`${pkg.value}`, "pkg", "namespace", ""},
		{`${pkg.value}`, "value", "variable", ""},
		{`${other}`, "other", "variable", ""},
		{`${tail}`, "tail", "variable", ""},
	})
	literal := strings.Index(source, `${literal}`)
	for _, span := range spans {
		if span.Start <= literal && literal < span.End && span.Type == "string" && span.End >= literal+len(`${literal}`) {
			return
		}
	}
	t.Fatal("escaped interpolation was not kept inside its string span")
}

func TestSemanticTokensRecoverInsideStatements(t *testing.T) {
	const source = `class container {
	$broken = )
	$names = module.lookup(
		"alpha",
	)
	generic:item "nested" {
		bad_field => @
		after => $names->host,
	}
}
collect series:item "later" {
	Meta:export => true,
}
$last = 42 # after errors
`
	_, strictErr := LexParse(strings.NewReader(source))
	tree, spans, err := LexParseWithSemanticTokens(source)
	if err == nil || tree != nil || strictErr == nil {
		t.Fatalf("malformed source was accepted: strict=%v editor=%v", strictErr, err)
	}
	if *err.(*LexParseErr) != *strictErr.(*LexParseErr) {
		t.Fatalf("editor error = %#v, strict error = %#v", err, strictErr)
	}
	assertSemanticRoles(t, source, spans, []semanticExpectation{
		{"class container", "container", "class", "definition"},
		{"$broken =", "broken", "variable", ""},
		{"module.lookup", "module", "namespace", ""},
		{"module.lookup", "lookup", "function", ""},
		{`generic:item "nested"`, "item", "class", ""},
		{"after =>", "after", "property", ""},
		{"->host", "host", "property", ""},
		{"collect series:item", "series", "namespace", ""},
		{"collect series:item", "item", "class", ""},
		{"Meta:export", "export", "property", ""},
		{"$last = 42", "42", "number", ""},
		{"# after errors", "# after errors", "comment", ""},
	})
}

type semanticExpectation struct{ context, text, role, modifier string }

func assertSemanticRoles(t *testing.T, source string, spans []TokenSpan, expectations []semanticExpectation) {
	t.Helper()
	byStart := make(map[int]TokenSpan, len(spans))
	end := 0
	for _, span := range spans {
		if span.Start < end || span.Start >= span.End || span.End > len(source) {
			t.Fatalf("invalid span after offset %d: %+v", end, span)
		}
		byStart[span.Start] = span
		end = span.End
	}
	for _, want := range expectations {
		context := strings.Index(source, want.context)
		within := strings.Index(want.context, want.text)
		if context < 0 || within < 0 {
			t.Fatalf("invalid test context %q for %q", want.context, want.text)
		}
		start := context + within
		if got := byStart[start]; got.End != start+len(want.text) || got.Type != want.role || strings.Join(got.Modifiers, ",") != want.modifier {
			t.Errorf("%q in %q: got %+v; want [%d,%d) %s %s", want.text, want.context, got, start, start+len(want.text), want.role, want.modifier)
		}
	}
}
