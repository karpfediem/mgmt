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

package analysis_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/purpleidea/mgmt/lang/analysis"
)

func TestStaticGraphProblems(t *testing.T) {
	const printFloat = `print [fmt.printf("%f", $value)] {}`
	for _, tc := range []struct {
		name, text, message, source string
	}{
		{
			name: "division in a used binding",
			text: `import "fmt"
$result = 42/0
print "math" {
	msg => fmt.printf("42/0 = %f", $result),
}`,
			message: "divide by zero",
			source:  "42/0",
		},
		{
			name:    "folded divisor",
			text:    "import \"fmt\"\n$zero = 7 - 7\n$value = 42 / $zero\n" + printFloat,
			message: "divide by zero",
		},
		{
			name:    "negative float zero",
			text:    "import \"fmt\"\n$value = 42.0/-0.0\n" + printFloat,
			message: "divide by zero",
			source:  "42.0/-0.0",
		},
		{
			name:    "missing list index",
			text:    "$value = [\"one\"][2]\nprint [$value] {}",
			message: "list index not present",
			source:  `["one"][2]`,
		},
		{
			name:    "missing map key",
			text:    "$value = {\"one\" => \"first\"}[\"two\"]\nprint [$value] {}",
			message: "map key not present",
			source:  `{"one" => "first"}["two"]`,
		},
		{
			name:    "selected expression branch",
			text:    "import \"fmt\"\n$yes = true\n$value = if $yes { 42/0 } else { 1.0 }\n" + printFloat,
			message: "divide by zero",
			source:  "42/0",
		},
		{
			name:    "selected recovery fallback",
			text:    "import \"fmt\"\n$value = (42/0) <|> (13/0)\n" + printFloat,
			message: "divide by zero",
			source:  "13/0",
		},
		{
			name: "used include argument",
			text: `import "fmt"
class consume($value float) {
	print [fmt.printf("%f", $value)] {}
}
include consume(42/0)`,
			message: "divide by zero",
			source:  "42/0",
		},
		{
			name: "another use does not recover this graph path",
			text: `import "fmt"
$value = 42/0
print [fmt.printf("%f", $value <|> 1.0)] {}
print [fmt.printf("%f", $value)] {}`,
			message: "divide by zero",
			source:  "42/0",
		},
		{
			name: "duplicate meta in a checked aggregate",
			text: `print "meta" {
	Meta => struct{
		noop => false,
		retry => 0,
		retryreset => false,
		delay => 0,
		timeout => 0,
		poll => 0,
		limit => 1.0,
		burst => 0,
		reset => false,
		sema => ["example:1"],
		rewatch => false,
		realize => false,
		dollar => false,
		hidden => false,
		export => ["host"],
		async => false,
		reverse => false,
		autoedge => false,
		autogroup => false,
	},
	Meta:noop => true,
}`,
			message: "resource has duplicate meta entry of: noop",
			source:  "Meta:noop => true,",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			entry := filepath.Join(dir, "main.mcl")
			files := map[string]string{entry: tc.text}
			diagnostics := analysis.NewWorkspaceSnapshot(dir, files, nil).Diagnostics(context.Background(), entry)
			diagnostic := requireStaticGraphWarning(t, diagnostics, tc.message)
			if tc.source != "" {
				start := strings.Index(tc.text, tc.source)
				want := analysis.Span{Path: entry, Start: start, End: start + len(tc.source)}
				if diagnostic.Span != want {
					t.Errorf("source span = %+v, want %+v (%q)", diagnostic.Span, want, tc.source)
				}
			}
		})
	}
}

func TestStaticGraphDoesNotDiagnoseUnprovenErrors(t *testing.T) {
	for _, tc := range []struct {
		name, text string
	}{
		{"nonzero arithmetic", `
print [fmt.printf("%f", 42 / (6 + 1))] {}`},
		{"valid constant lookup", `
print [["one"][0], {"one" => "two"}["one"]] {}`},
		{"caught arithmetic and lookup errors", `
print [fmt.printf("%f", (42/0) <|> 1.0), ["one"][2] <|> "default"] {}`},
		{"unused recovery fallback", `
print [fmt.printf("%f", 1.0 <|> (42/0))] {}`},
		{"unselected expression branch", `
$value = if false { 42/0 } else { 1.0 }
print [fmt.printf("%f", $value)] {}`},
		{"unselected statement branch", `
if false {
	print [fmt.printf("%f", 42/0)] {}
}`},
		{"unselected resource field", `
print "guard" {
	msg => false ?: fmt.printf("%f", 42/0),
}`},
		{"empty loop", `
$empty []int = []
for $i, $v in $empty {
	print [fmt.printf("%f", 42/0)] {}
}`},
		{"unused definitions and include argument", `
$unused = 42/0
func uncalled() float { 42/0 }
class ignore($value float) {
	print "safe" {}
}
include ignore(42/0)`},
		{"dynamic divisor and branch", `
import "test"
$value = 42 / test.fastcount()
$guard = if test.fastcount() == 0 { 42/0 } else { 1.0 }
print [fmt.printf("%f %f", $value, $guard)] {}`},
		{"callee can recover an argument error", `
func guarded($value float) float { $value <|> 1.0 }
print [fmt.printf("%f", guarded(42/0))] {}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			entry := filepath.Join(dir, "main.mcl")
			files := map[string]string{entry: "import \"fmt\"\n" + tc.text}
			if diagnostics := analysis.NewWorkspaceSnapshot(dir, files, nil).Diagnostics(context.Background(), entry); len(diagnostics) != 0 {
				t.Errorf("unexpected diagnostics: %+v", diagnostics)
			}
		})
	}
}

func TestStaticGraphImportedSourceSpan(t *testing.T) {
	dir := t.TempDir()
	entry := filepath.Join(dir, "main.mcl")
	const depText = "$result = 42/0"
	for _, tc := range []struct {
		name, path, source string
	}{
		{"file", "dep.mcl", "dep.mcl"},
		{"module directory", "dep/", "dep/src/export.mcl"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			importStmt := `import "` + tc.path + `" as dep`
			text := "import \"fmt\"\n" + importStmt + "\n" + `print [fmt.printf("%f", $dep.result)] {}`
			dep := filepath.Join(dir, tc.source)
			files := map[string]string{entry: text, dep: depText}
			if tc.path == "dep/" {
				files[filepath.Join(dir, "dep", "metadata.yaml")] = "main: src/export.mcl\n"
			}
			diagnostics := analysis.NewWorkspaceSnapshot(dir, files, nil).Diagnostics(context.Background(), entry)
			diagnostic := requireStaticGraphWarning(t, diagnostics, "divide by zero")
			want := diagnosticSpan(dep, depText, "42/0")
			anchor := diagnosticSpan(entry, text, importStmt)
			if diagnostic.Span != want || len(diagnostic.ImportSpans) != 1 || diagnostic.ImportSpans[0] != anchor {
				t.Fatalf("diagnostic = %+v, want origin %+v and import site %+v", diagnostic, want, anchor)
			}
		})
	}
}

func TestStaticGraphLookupMessagesStayCompact(t *testing.T) {
	dir := t.TempDir()
	entry := filepath.Join(dir, "main.mcl")
	const prefix = "missing-"
	longKey := prefix + strings.Repeat("界", 200)
	sharedValue := strings.Repeat("shared-value", 100)
	for _, tc := range []struct {
		name, expr, want string
	}{
		{
			name: "list",
			expr: `[$item, $item, $item][3]`,
			want: "list index not present, got: 3, len is: 3",
		},
		{
			name: "map",
			expr: `{"existing" => $item}["` + longKey + `"]`,
			want: `map key not present, want: "` + prefix + strings.Repeat("界", 18) + `"...`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := `$item = "` + sharedValue + "\"\n$value = " + tc.expr
			diagnose := func(expression string) []analysis.Diagnostic {
				text := source + expression + "\nprint [$value] {}"
				return analysis.NewWorkspaceSnapshot(dir, map[string]string{entry: text}, nil).Diagnostics(context.Background(), entry)
			}
			got := requireStaticGraphWarning(t, diagnose(""), tc.want)
			if got.Message != tc.want {
				t.Errorf("lookup failure = %q, want %q", got.Message, tc.want)
			}
			if diagnostics := diagnose(` <|> "fallback"`); len(diagnostics) != 0 {
				t.Errorf("caught lookup should not produce diagnostics: %+v", diagnostics)
			}
		})
	}
}

func requireStaticGraphWarning(t *testing.T, diagnostics []analysis.Diagnostic, message string) analysis.Diagnostic {
	t.Helper()
	if len(diagnostics) != 1 || !diagnostics[0].Warning || !strings.Contains(diagnostics[0].Message, message) {
		t.Fatalf("diagnostics = %+v, want one warning containing %q", diagnostics, message)
	}
	return diagnostics[0]
}
