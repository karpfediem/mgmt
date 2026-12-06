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
// modules which link with the embedded mcl code, contain a copy of their source code in
// the authoritative form) containing parts covered by the terms of any other
// license, the licensors of this program grant you additional permission to
// convey the resulting work. Furthermore, the licensors of this program grant
// you additional permission to update this
// additional permission if he deems it necessary to achieve the goals of this
// additional permission.
//
// SPDX-License-Identifier: GPL-3.0-or-later

package analysis_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/purpleidea/mgmt/lang/analysis"
)

func diagnosticSpan(path, text, part string) analysis.Span {
	start := strings.Index(text, part)
	return analysis.Span{Path: path, Start: start, End: start + len(part)}
}

func TestDiagnosticsCompilerLocations(t *testing.T) {
	tests := []struct {
		name, text, part, message string
		warning                   bool
	}{
		{"syntax and UTF-8", `print "🦊" {} §`, "§", "unrecognized", false},
		{"scope and UTF-8", `print ["🦊", $absent] {}`, "$absent", "does not exist in this scope", false},
		{"missing import", "# comment\nimport \"no.mcl\" as nope", `import "no.mcl" as nope`, "local import", false},
		{"literal type annotation", `$enabled bool = 1`, "1", "int != bool", false},
		{"unused declaration type", "$value = 1\n$enabled bool = $value", "$value", "declared as bool", true},
		{"unused list shape", `$bad str = [1]`, "[1]", "declared as str", true},
		{"call argument type", "func label($value int) str { \"ok\" }\nprint label(\"bad\") {}", `label("bad")`, "type error", false},
		{"include arity", "class cell($arg str) {}\ninclude cell()", "include cell()", "expected 1 args but got 0", false},
		{"include argument type", "class cell($arg str) {}\ninclude cell(\n42,\n)", "42", "type error", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			workspace := analysis.NewWorkspaceSnapshot("/snapshot", map[string]string{entry: tt.text}, nil)
			got := workspace.Diagnostics(context.Background(), entry)
			// When a token occurs in the declaration and its use, select the use.
			start := strings.LastIndex(tt.text, tt.part)
			want := analysis.Span{Path: entry, Start: start, End: start + len(tt.part)}
			if len(got) != 1 || got[0].Span != want || got[0].Warning != tt.warning || !strings.Contains(got[0].Message, tt.message) {
				t.Fatalf("Diagnostics = %+v, want %q at %+v (warning: %t)", got, tt.message, want, tt.warning)
			}
		})
	}
}

func TestDiagnosticsDeclarationConstraints(t *testing.T) {
	var dag strings.Builder
	dag.WriteString("$v0 = 1\n")
	// Each branch reaches the same bound expression. This small source
	// would expand to over 16 million visits without alias memoization.
	for i := 1; i <= 24; i++ {
		fmt.Fprintf(&dag, "$v%d = if true { $v%d } else { $v%d }\n", i, i-1, i-1)
	}
	dag.WriteString("$result int = $v24")
	good := dag.String()

	ctx := context.Background()
	for _, text := range []string{`$good []int = [1]`, good} {
		snapshot := analysis.NewWorkspaceSnapshot("/snapshot", map[string]string{entry: text}, nil)
		if got := snapshot.Diagnostics(ctx, entry); len(got) != 0 {
			t.Fatalf("valid declaration: %+v", got)
		}
	}

	bad := strings.Replace(good, "$result int", "$result str", 1)
	snapshot := analysis.NewWorkspaceSnapshot("/snapshot", map[string]string{entry: bad}, nil)
	diagnostics := snapshot.Diagnostics(ctx, entry)
	start := strings.LastIndex(bad, "$v24")
	want := analysis.Span{Path: entry, Start: start, End: start + len("$v24")}
	if len(diagnostics) != 1 || diagnostics[0].Span != want || !diagnostics[0].Warning || !strings.Contains(diagnostics[0].Message, "declared as str") {
		t.Fatalf("Diagnostics = %+v, want the alias type warning at %+v", diagnostics, want)
	}
}

func TestDiagnosticsImportedSnapshotLocations(t *testing.T) {
	const middle = "/snapshot/middle.mcl"
	const leaf = "/snapshot/folder/src/leaf.mcl"
	const mainImport = `import "middle.mcl" as mid`
	const middleImport = `import "folder/" as leaf`
	const middleText = "# dependency\n" + middleImport + "\nclass cell($arg) {\ninclude leaf.cell($arg)\n}"
	text := "# entry\n" + mainImport + "\ninclude mid.cell(42)"
	tests := []struct {
		name, leafText, part, message string
	}{
		{"syntax", "$ok = \"🦊\"\n$broken = §", "§", "unrecognized"},
		{"scope", "$ok = \"🦊\"\n$broken = $unknown", "$unknown", "does not exist in this scope"},
		{"type", "class cell($arg) {\nprint \"typed\" { msg => $arg, }\n}", "msg => $arg,", "type error"},
		{"illegal module statement", `print "not exported" {}`, `print "not exported" {}`, "module contains unused statements"},
		{"missing nested import", "# missing\nimport \"missing.mcl\" as missing", `import "missing.mcl" as missing`, "local import"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			workspace := analysis.NewWorkspaceSnapshot("/snapshot", map[string]string{
				entry:                           text,
				middle:                          middleText,
				"/snapshot/folder/metadata.yaml": "main: src/leaf.mcl\n",
				leaf:                            tt.leafText,
			}, nil)
			got := workspace.Diagnostics(context.Background(), entry)
			want := diagnosticSpan(leaf, tt.leafText, tt.part)
			// The resource type invariant can select the field or the value;
			// either must stay within the offending imported field.
			if len(got) != 1 || got[0].Warning || got[0].Span.Path != want.Path || got[0].Span.Start < want.Start || got[0].Span.End > want.End || got[0].Span.End <= got[0].Span.Start || !strings.Contains(got[0].Message, tt.message) {
				t.Fatalf("Diagnostics = %+v, want error %q in %+v", got, tt.message, want)
			}
			anchors := []analysis.Span{diagnosticSpan(entry, text, mainImport), diagnosticSpan(middle, middleText, middleImport)}
			if !slices.Equal(got[0].ImportSpans, anchors) {
				t.Fatalf("import anchors = %+v, want %+v", got[0].ImportSpans, anchors)
			}
		})
	}
}

func TestDiagnosticsIncludeStructRequirements(t *testing.T) {
	const dep = "/snapshot/dep.mcl"
	const lookup = "$st->second"
	class := "class cell($st) {\n$first str = $st->first\n$second str = " + lookup + "\n}"
	arg := `struct {first => "x"}`
	for _, tc := range []struct {
		name, main, dependency string
		wantWarning            bool
	}{
		{"local", class + "\ninclude cell(" + arg + ")", "", true},
		{"imported", "import \"dep.mcl\" as dep\ninclude dep.cell(" + arg + ")", class, true},
		{"required field supplied", class + `
include cell(struct {first => "x", second => "y"})`, "", false},
		{"optional", strings.Replace(class, lookup, lookup+` <|> "default"`, 1) + "\ninclude cell(" + arg + ")", "", false},
		{"parenthesized required lookup", strings.Replace(class, lookup, `(`+lookup+`) <|> "default"`, 1) + "\ninclude cell(" + arg + ")", "", true},
		{"shadowed", `class cell($st) {
$first str = $st->first
class inner($st) {
$value str = $st->second
}
include inner(struct {second => "present"})
}
include cell(` + arg + ")", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := map[string]string{entry: tc.main}
			if tc.dependency != "" {
				files[dep] = tc.dependency
			}
			workspace := analysis.NewWorkspaceSnapshot("/snapshot", files, nil)
			got := workspace.Diagnostics(context.Background(), entry)
			if !tc.wantWarning {
				if len(got) != 0 {
					t.Fatalf("Diagnostics = %+v, want no diagnostics", got)
				}
				return
			}
			want := diagnosticSpan(entry, tc.main, arg)
			if len(got) != 1 || !got[0].Warning || !strings.Contains(got[0].Message, "second") || got[0].Span.Path != entry || got[0].Span.Start != want.Start || got[0].Span.End > want.End {
				t.Fatalf("Diagnostics = %+v, want a warning about second at %+v", got, want)
			}
			path := entry
			if tc.dependency != "" {
				path = dep
			}
			want = diagnosticSpan(path, files[path], lookup)
			if !slices.Equal(got[0].Related, []analysis.Span{want}) || len(got[0].ImportSpans) != 0 {
				t.Fatalf("Diagnostics = %+v, want explanatory lookup %+v without an import anchor", got, want)
			}
		})
	}
}

func TestDiagnosticsIncludeStructAdvisoriesOncePerSite(t *testing.T) {
	const text = `class cell($st) {
  $needed = $st->needed
}
class wrapper($name) {
  include cell(struct {typo => "nested"})
}
include wrapper("one")
include wrapper("two")
include cell(struct {typo => "top-level"})
`
	const missing = "is missing 1 inferred struct field for `$st`: needed"
	const unused = "supplies 1 unused struct field for `$st`: typo"
	want := map[int]string{
		strings.Index(text, `struct {typo => "nested"}`):    missing,
		strings.Index(text, `typo => "nested"`):             unused,
		strings.Index(text, `struct {typo => "top-level"}`): missing,
		strings.Index(text, `typo => "top-level"`):          unused,
	}
	workspace := analysis.NewWorkspaceSnapshot("/snapshot", map[string]string{entry: text}, nil)
	got := workspace.Diagnostics(t.Context(), entry)
	if len(got) != len(want) {
		t.Fatalf("Diagnostics = %+v, want one missing and unused advisory at each written include", got)
	}
	for _, diagnostic := range got {
		message, ok := want[diagnostic.Span.Start]
		if !ok || !diagnostic.Warning || diagnostic.Span.Path != entry || !strings.Contains(diagnostic.Message, message) {
			t.Fatalf("unexpected include advisory: %+v", diagnostic)
		}
		delete(want, diagnostic.Span.Start)
	}
}

func TestDiagnosticsRecoveryStillChecksTypes(t *testing.T) {
	// The fallback will never run, but its type must still match the primary.
	const text = `print ["valid" <|> 42] {}`
	workspace := analysis.NewWorkspaceSnapshot("/snapshot", map[string]string{entry: text}, nil)
	if got := workspace.Diagnostics(t.Context(), entry); len(got) != 1 || got[0].Warning || !strings.Contains(got[0].Message, "type error") {
		t.Fatalf("Diagnostics = %+v, want a type error in the unused fallback", got)
	}
}

func TestDiagnosticsDoesNotSpeculateCalls(t *testing.T) {
	// The inner printf would evaluate to "%d" and make the outer call reject
	// the string argument if the compiler were to call it during analysis.
	const text = `import "fmt"
print [fmt.printf(fmt.printf("%s", "%d"), "not an int")] {}`
	workspace := analysis.NewWorkspaceSnapshot("/snapshot", map[string]string{entry: text}, nil)
	if got := workspace.Diagnostics(context.Background(), entry); len(got) != 0 {
		t.Fatalf("dynamic format string should not be evaluated: %+v", got)
	}
	literal := strings.Replace(text, `fmt.printf("%s", "%d")`, `"%d"`, 1)
	workspace = analysis.NewWorkspaceSnapshot("/snapshot", map[string]string{entry: literal}, nil)
	if got := workspace.Diagnostics(context.Background(), entry); len(got) != 1 || got[0].Warning || !strings.Contains(got[0].Message, "type error") {
		t.Fatalf("literal format string should be type checked: %+v", got)
	}
}
