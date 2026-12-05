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
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/purpleidea/mgmt/lang/analysis"
)

const entry = "/snapshot/main.mcl"

func checkReference(t *testing.T, result *analysis.Result, path string, offset int, declPath string, declStart int, name, typ string) {
	t.Helper()
	got, ok := result.Lookup(path, offset)
	want := analysis.Reference{
		Declaration: analysis.Span{Path: declPath, Start: declStart, End: declStart + len(name)},
		Type:        typ,
	}
	if !ok || got != want {
		t.Errorf("Lookup(%q, %d) = %+v, %t; want %+v", path, offset, got, ok, want)
	}
}

func TestAnalyzeShadowing(t *testing.T) {
	text := `$value = "outer"
class child($value str) {
	print $value {}
}
include child("inner")
print $value {}`
	result, err := analysis.Analyze(context.Background(), entry, map[string]string{entry: text})
	if err != nil {
		t.Fatal(err)
	}
	checkReference(t, result, entry, strings.Index(text, "print $value")+len("print "), entry, strings.Index(text, "($value")+2, "value", "str")
	checkReference(t, result, entry, strings.LastIndex(text, "$value"), entry, 1, "value", "str")
}

func TestAnalyzePolymorphicAndUnusedTypes(t *testing.T) {
	text := `import "fmt"
func copy($param) { $param }
$left = copy(42)
$right = copy("right")
$unusedsource = "not checked"
$unused = $unusedsource
print [fmt.printf("%v", $left), $right] {}
`
	for _, tc := range []struct {
		name, argument, leftType, paramType string
	}{
		{"disagree", "42", "int", ""},
		{"agree", `"left"`, "str", "str"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text := strings.Replace(text, "42", tc.argument, 1)
			result, err := analysis.Analyze(context.Background(), entry, map[string]string{entry: text})
			if err != nil {
				t.Fatal(err)
			}
			checkReference(t, result, entry, strings.LastIndex(text, "$param"), entry, strings.Index(text, "$param")+1, "param", tc.paramType)
			checkReference(t, result, entry, strings.LastIndex(text, "$left"), entry, strings.Index(text, "$left")+1, "left", tc.leftType)
			checkReference(t, result, entry, strings.LastIndex(text, "$right"), entry, strings.Index(text, "$right")+1, "right", "str")
			checkReference(t, result, entry, strings.LastIndex(text, "$unusedsource"), entry, strings.Index(text, "$unusedsource")+1, "unusedsource", "")
		})
	}
}

func TestAnalyzeUnsavedImports(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "main.mcl")
	dep := filepath.Join(dir, "sub", "dep.mcl")
	leaf := filepath.Join(dir, "sub", "inner.mcl")
	rootText := `import "sub/dep.mcl" as dep
print [$dep . value] {}`
	depText := `import "inner.mcl" as inner
$value = $inner.leaf`
	files := map[string]string{root: rootText, dep: depText, leaf: `$leaf = "from snapshot"`}
	result, err := analysis.Analyze(context.Background(), root, files)
	if err != nil {
		t.Fatal(err)
	}
	checkReference(t, result, root, strings.LastIndex(rootText, "value"), dep, strings.Index(depText, "$value")+1, "value", "str")
	checkReference(t, result, dep, strings.LastIndex(depText, "leaf"), leaf, 1, "leaf", "str")

	files[leaf] = "# unsaved edit\n$leaf = \"new text\""
	revised, err := analysis.Analyze(context.Background(), root, files)
	if err != nil {
		t.Fatal(err)
	}
	checkReference(t, revised, dep, strings.LastIndex(depText, "leaf"), leaf, strings.Index(files[leaf], "$leaf")+1, "leaf", "str")
	checkReference(t, result, dep, strings.LastIndex(depText, "leaf"), leaf, 1, "leaf", "str")

	if err := os.Mkdir(filepath.Dir(leaf), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(leaf, []byte(files[leaf]+"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	delete(files, leaf)
	if result, err := analysis.Analyze(context.Background(), root, files); err == nil || result != nil {
		t.Fatalf("an omitted import must not resolve against the host filesystem: result=%v, error=%v", result, err)
	}
}

func TestAnalyzeFailuresAndRepair(t *testing.T) {
	text := `$value = 42
print "test" {
	msg => $value,
}
`
	files := map[string]string{entry: text}
	result, err := analysis.Analyze(context.Background(), entry, files)
	if err == nil || result == nil {
		t.Fatalf("type error should preserve definitions: result=%v, error=%v", result, err)
	}
	checkReference(t, result, entry, strings.LastIndex(text, "$value"), entry, 1, "value", "")

	files[entry] = strings.Replace(text, "42", `"fixed"`, 1)
	result, err = analysis.Analyze(context.Background(), entry, files)
	if err != nil {
		t.Fatal(err)
	}
	checkReference(t, result, entry, strings.LastIndex(files[entry], "$value"), entry, 1, "value", "str")

	for _, broken := range []string{`$value = `, `print $absent {}`} {
		files[entry] = broken
		if result, err := analysis.Analyze(context.Background(), entry, files); err == nil || result != nil {
			t.Errorf("parse/scope error for %q should return no result: result=%v, error=%v", broken, result, err)
		}
	}
}

func TestAnalyzeInterpolationSourceBytes(t *testing.T) {
	text := `$value = "world"
print "🦊 \${value} \\${value} \"quoted\" café ${value}" {}
print ["é", $value] {}
`
	result, err := analysis.Analyze(context.Background(), entry, map[string]string{entry: text})
	if err != nil {
		t.Fatal(err)
	}
	first := strings.Index(text, `\\${value}`) + len(`\\${`)
	last := strings.LastIndex(text, "${value}") + len("${")
	checkReference(t, result, entry, first, entry, 1, "value", "str")
	checkReference(t, result, entry, last, entry, 1, "value", "str")
	checkReference(t, result, entry, strings.LastIndex(text, "$value"), entry, 1, "value", "str")
	for _, off := range []int{strings.Index(text, `\${value}`) + len(`\${`), first - 1, first + len("value"), last + len("value")} {
		if ref, ok := result.Lookup(entry, off); ok {
			t.Errorf("offset %d is not inside a written variable: %+v", off, ref)
		}
	}
}

func TestAnalyzeDoesNotSpeculateCalls(t *testing.T) {
	// The inner printf would evaluate to "%d". Static analysis must not
	// execute it, so the outer call is checked with a dynamic format string.
	text := `import "fmt"
$value = "not an int"
print [fmt.printf(fmt.printf("%s", "%d"), $value)] {}
`
	files := map[string]string{entry: text}
	result, err := analysis.Analyze(context.Background(), entry, files)
	if err != nil {
		t.Fatalf("checking the dynamic format must not execute it: %v", err)
	}
	checkReference(t, result, entry, strings.LastIndex(text, "$value"), entry, strings.Index(text, "$value")+1, "value", "str")

	// A written literal format, in contrast, is available to static checking.
	files[entry] = strings.Replace(text, `fmt.printf("%s", "%d")`, `"%d"`, 1)
	if _, err := analysis.Analyze(context.Background(), entry, files); err == nil {
		t.Fatal("a literal integer format must reject a string argument")
	}
}
