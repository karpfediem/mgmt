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
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/purpleidea/mgmt/lang/analysis"

	"golang.org/x/sys/unix"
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

func checkReferences(t *testing.T, result *analysis.Result, path string, offset int, includeDeclaration bool, want ...analysis.Span) {
	t.Helper()
	got := result.References(path, offset, includeDeclaration)
	if !slices.Equal(got, want) {
		t.Errorf("References(%q, %d, %t) = %v; want %v", path, offset, includeDeclaration, got, want)
	}
}

func TestReferencesUnusedDeclaration(t *testing.T) {
	text := "$ \tunused = \"never read\"\nfunc ignore($argument str) { \"constant\" }"
	result, err := analysis.Analyze(context.Background(), entry, map[string]string{entry: text})
	if err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"unused", "argument"} {
		start := strings.Index(text, name)
		decl := analysis.Span{Path: entry, Start: start, End: start + len(name)}
		tokenStart := strings.LastIndex(text[:start], "$")
		for cursor := tokenStart; cursor < decl.End; cursor++ {
			checkReferences(t, result, entry, cursor, false)
			checkReferences(t, result, entry, cursor, true, decl)
			if got, ok := result.Lookup(entry, cursor); ok {
				t.Errorf("Lookup on declaration at %d = %+v; want no use", cursor, got)
			}
		}
		checkReferences(t, result, entry, decl.End, true)
	}
}

func TestReferencesCallableBindings(t *testing.T) {
	const text = `import "fmt"
func identity($value) { $value }
func same($item) { identity($item) }
$same = func() str { "lambda" }
class same {
	print "outer class" {}
}
func unused() str { "unused function" }
class unused {
	print "unused class" {}
}
class wrapper : same($title str) {
	print [$title] {}
}
class wrapper($label str) {
	func same($value) { identity($value) }
	include same($label)
	print [same($label)] {}
}
include same as unused
include wrapper("one") as first
include wrapper("two") as second
include first . same("nested")
if same(true) {}
if first . same(true) {}
print [second.same("second"), fmt.printf("%s", same("outer")), $same(), func() { "anon" }(), "a" + "b"] {}
`
	result, err := analysis.Analyze(context.Background(), entry, map[string]string{entry: text})
	if err != nil {
		t.Fatal(err)
	}

	span := func(fragment, name string) analysis.Span {
		t.Helper()
		start, relative := strings.Index(text, fragment), strings.Index(fragment, name)
		if start < 0 || relative < 0 {
			t.Fatalf("cannot locate %q in fixture fragment %q", name, fragment)
		}
		return analysis.Span{Path: entry, Start: start + relative, End: start + relative + len(name)}
	}

	// Each group is one declaration followed by its written uses in source
	// order. Repeated class expansion and different instantiations of a
	// polymorphic function must not duplicate the uses in their bodies.
	for _, group := range [][]analysis.Span{
		{span("func identity", "identity"), span("identity($item)", "identity"), span("{ identity($value)", "identity")},
		{span("func same($item)", "same"), span("if same(true)", "same"), span(`same("outer")`, "same")},
		{span("class same {", "same"), span("include same as", "same")},
		{span("$same = ", "same"), span("$same()", "$same")},
		{span("func unused", "unused")},
		{span("class unused", "unused")},
		{span("class wrapper : same", "wrapper : same"), span("include same($label)", "same"), span("include first . same", "first . same")},
		{span("class wrapper($label", "wrapper"), span(`include wrapper("one")`, "wrapper"), span(`include wrapper("two")`, "wrapper")},
		{span("func same($value)", "same"), span("[same($label)", "same"), span("if first . same(true)", "first . same"), span(`second.same("second")`, "second.same")},
	} {
		for _, query := range group {
			checkReferences(t, result, entry, query.Start, true, group...)
			checkReferences(t, result, entry, query.End-1, false, group[1:]...)
			checkReferences(t, result, entry, query.End, true)
		}
	}

	for _, query := range []analysis.Span{
		span("as unused", "unused"), // Same spelling as real declarations.
		span("fmt.printf(", "fmt.printf"),
		span(`func() { "anon" }()`, "func"),
		span(`"a" + "b"`, "+"),
	} {
		checkReferences(t, result, entry, query.Start, true)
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

	innerDecl := strings.Index(text, "($value") + 2
	innerUse := strings.Index(text, "print $value") + len("print ")
	outerUse := strings.LastIndex(text, "$value")
	checkReference(t, result, entry, innerUse, entry, innerDecl, "value", "str")
	checkReference(t, result, entry, outerUse, entry, 1, "value", "str")

	checkReferences(t, result, entry, innerDecl, true,
		analysis.Span{Path: entry, Start: innerDecl, End: innerDecl + len("value")},
		analysis.Span{Path: entry, Start: innerUse, End: innerUse + len("$value")},
	)
	checkReferences(t, result, entry, outerUse, false,
		analysis.Span{Path: entry, Start: outerUse, End: outerUse + len("$value")},
	)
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
			decl := strings.Index(text, "$param") + 1
			use := strings.LastIndex(text, "$param")
			checkReference(t, result, entry, use, entry, decl, "param", tc.paramType)
			checkReference(t, result, entry, strings.LastIndex(text, "$left"), entry, strings.Index(text, "$left")+1, "left", tc.leftType)
			checkReference(t, result, entry, strings.LastIndex(text, "$right"), entry, strings.Index(text, "$right")+1, "right", "str")
			checkReference(t, result, entry, strings.LastIndex(text, "$unusedsource"), entry, strings.Index(text, "$unusedsource")+1, "unusedsource", "")

			checkReferences(t, result, entry, use, true,
				analysis.Span{Path: entry, Start: decl, End: decl + len("param")},
				analysis.Span{Path: entry, Start: use, End: use + len("$param")},
			)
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

	use := strings.Index(rootText, "$dep")
	decl := strings.Index(depText, "$value") + 1
	checkReferences(t, result, dep, decl-1, true,
		analysis.Span{Path: root, Start: use, End: use + len("$dep . value")},
		analysis.Span{Path: dep, Start: decl, End: decl + len("value")},
	)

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
	use := strings.LastIndex(text, "$value")
	checkReference(t, result, entry, use, entry, 1, "value", "")
	checkReferences(t, result, entry, 0, false,
		analysis.Span{Path: entry, Start: use, End: use + len("$value")},
	)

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
	plain := strings.LastIndex(text, "$value")
	checkReference(t, result, entry, plain, entry, 1, "value", "str")
	checkReferences(t, result, entry, first, false,
		analysis.Span{Path: entry, Start: first, End: first + len("value")},
		analysis.Span{Path: entry, Start: last, End: last + len("value")},
		analysis.Span{Path: entry, Start: plain, End: plain + len("$value")},
	)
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

func writeWorkspaceFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0644); err != nil {
		t.Fatal(err)
	}
}

func checkSource(t *testing.T, result *analysis.Result, path, want string) {
	t.Helper()
	if got, ok := result.Source(path); !ok || got != want {
		t.Errorf("Source(%q) = %q, %t; want %q", path, got, ok, want)
	}
}

func TestAnalyzeWorkspaceSources(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	main := filepath.Join(root, "app", "main.mcl")
	dep := filepath.Join(root, "lib", "dep.mcl")
	virtual := filepath.Join(root, "lib", "virtual", "main.mcl")
	leaf := filepath.Join(root, "leaf.mcl")
	unused := filepath.Join(root, "unused.mcl")
	unusedOverlay := filepath.Join(root, "unopened", "buffer.mcl")

	mainText := `import "../lib/dep.mcl" as dep
print [$dep.value] {}`
	depText := `import "virtual/" as virtual
$value = $virtual.exported`
	virtualText := `import "../../leaf.mcl" as leaf
$exported = $leaf.value`
	oldLeaf := `$value = "saved café"`
	writeWorkspaceFile(t, main, mainText)
	writeWorkspaceFile(t, dep, `$value = 42`)
	writeWorkspaceFile(t, leaf, oldLeaf)
	writeWorkspaceFile(t, unused, `$broken = `)
	overlays := map[string]string{dep: depText, virtual: virtualText, unusedOverlay: `$broken = `}

	result, err := analysis.AnalyzeWorkspace(ctx, root, main, overlays, nil)
	if err != nil {
		t.Fatal(err)
	}
	checkSource(t, result, main, mainText)
	checkSource(t, result, dep, depText)
	checkSource(t, result, virtual, virtualText)
	checkSource(t, result, leaf, oldLeaf)
	for _, path := range []string{unused, unusedOverlay} {
		if text, ok := result.Source(path); ok {
			t.Errorf("unused file %q captured as %q", path, text)
		}
	}
	checkReference(t, result, main, strings.LastIndex(mainText, "value"), dep, strings.Index(depText, "$value")+1, "value", "str")
	checkReference(t, result, dep, strings.LastIndex(depText, "exported"), virtual, strings.Index(virtualText, "$exported")+1, "exported", "str")
	use := strings.LastIndex(virtualText, "value")
	checkReference(t, result, virtual, use, leaf, 1, "value", "str")

	newLeaf := "# externally edited without opening the file\n" + oldLeaf
	writeWorkspaceFile(t, leaf, newLeaf)
	fresh, err := analysis.AnalyzeWorkspace(ctx, root, main, overlays, nil)
	if err != nil {
		t.Fatal(err)
	}
	checkSource(t, fresh, leaf, newLeaf)
	checkReference(t, fresh, virtual, use, leaf, strings.Index(newLeaf, "$value")+1, "value", "str")
	checkSource(t, result, leaf, oldLeaf)
	checkReference(t, result, virtual, use, leaf, 1, "value", "str")
}

func TestAnalyzeWorkspaceUsesSavedMetadata(t *testing.T) {
	for _, tc := range []struct {
		name, importPath, dir string
	}{
		{"local directory", "pkg/", "pkg"},
		{"saved module", "git://example.invalid/pkg", "modules/example.invalid/pkg"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			main := filepath.Join(root, "main.mcl")
			dir := filepath.Join(root, tc.dir)
			chosen := filepath.Join(dir, "nested", "export.mcl")
			metadata := filepath.Join(dir, "metadata.yaml")
			mainText := fmt.Sprintf("import %q as pkg\nprint [$pkg.value] {}", tc.importPath)
			valueText := "# selected by compiler metadata\n$value = \"selected\""
			writeWorkspaceFile(t, metadata, "main: nested/export.mcl\n")
			writeWorkspaceFile(t, filepath.Join(dir, "main.mcl"), `$different = 42`)
			writeWorkspaceFile(t, chosen, valueText)

			result, err := analysis.AnalyzeWorkspace(context.Background(), root, main, map[string]string{main: mainText}, nil)
			if err != nil {
				t.Fatal(err)
			}
			checkReference(t, result, main, strings.LastIndex(mainText, "value"), chosen, strings.Index(valueText, "$value")+1, "value", "str")
			checkSource(t, result, chosen, valueText)
		})
	}
}

func TestAnalyzeWorkspaceConfinesInputs(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	root := filepath.Join(base, "project")
	main := filepath.Join(root, "main.mcl")
	outside := filepath.Join(base, "project-neighbor", "dep.mcl")
	value := `$value = "saved"`
	writeWorkspaceFile(t, outside, value)
	writeWorkspaceFile(t, filepath.Join(root, "dep.mcl"), value)
	writeWorkspaceFile(t, filepath.Join(root, "bad-main", "metadata.yaml"), "main: ../../project-neighbor/dep.mcl\n")
	writeWorkspaceFile(t, filepath.Join(root, "bad-metadata", "main.mcl"), value)
	writeWorkspaceFile(t, filepath.Join(root, "dep.yaml"), "main: main.mcl\n")
	for path, target := range map[string]string{
		"escape.mcl":                 "../project-neighbor/dep.mcl",
		"escape-dir":                 "../project-neighbor",
		"in-root-alias.mcl":          "dep.mcl",
		"bad-metadata/metadata.yaml": "../dep.yaml",
	} {
		if err := os.Symlink(target, filepath.Join(root, path)); err != nil {
			t.Fatal(err)
		}
	}

	for _, path := range []string{
		"../project-neighbor/dep.mcl",
		"%2e%2e/project-neighbor/dep.mcl",
		outside,
		"escape.mcl",
		"escape-dir/dep.mcl",
		"in-root-alias.mcl",
		"bad-main/",
		"bad-metadata/",
	} {
		t.Run(path, func(t *testing.T) {
			text := fmt.Sprintf("import %q as dep\nprint [$dep.value] {}", path)
			result, err := analysis.AnalyzeWorkspace(ctx, root, main, map[string]string{main: text}, nil)
			if err == nil || result != nil {
				t.Fatalf("unexpected success for %q: result=%v, error=%v", path, result, err)
			}
		})
	}

	for _, invalid := range []string{outside, "main.mcl", `print "raw" {}`} {
		if result, err := analysis.AnalyzeWorkspace(ctx, root, invalid, nil, nil); err == nil || result != nil {
			t.Errorf("unexpected success for entry %q: result=%v, error=%v", invalid, result, err)
		}
	}
	overlays := map[string]string{main: `print "main" {}`, outside: value}
	if result, err := analysis.AnalyzeWorkspace(ctx, root, main, overlays, nil); err == nil || result != nil {
		t.Errorf("unexpected success with outside overlay: result=%v, error=%v", result, err)
	}

	// An editor buffer at the same logical path does not open its saved link.
	alias := filepath.Join(root, "escape.mcl")
	mainText := "import \"escape.mcl\" as dep\nprint [$dep.value] {}"
	overlayText := "# editor contents\n$value = \"overlay\""
	result, err := analysis.AnalyzeWorkspace(ctx, root, main, map[string]string{main: mainText, alias: overlayText}, nil)
	if err != nil {
		t.Fatal(err)
	}
	checkSource(t, result, alias, overlayText)
	checkReference(t, result, main, strings.LastIndex(mainText, "value"), alias, strings.Index(overlayText, "$value")+1, "value", "str")
}

func TestAnalyzeWorkspaceRejectsPipe(t *testing.T) {
	root := t.TempDir()
	pipe := filepath.Join(root, "pipe.mcl")
	if err := unix.Mkfifo(pipe, 0600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		main := filepath.Join(root, "main.mcl")
		_, err := analysis.AnalyzeWorkspace(context.Background(), root, main, map[string]string{main: `import "pipe.mcl"`}, nil)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "not a regular workspace file") {
			t.Fatalf("expected rejection before opening a pipe, got %v", err)
		}
	case <-time.After(2 * time.Second):
		// If a regression blocked opening the pipe for reading, release it.
		if f, err := os.OpenFile(pipe, os.O_WRONLY|unix.O_NONBLOCK, 0); err == nil {
			f.Close()
		}
		t.Fatal("analyzing a pipe blocked")
	}
}
