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

package lsp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/purpleidea/mgmt/lang/analysis"
)

// A nested import, adapted from the analysis snapshot test, plus a function
// whose parameter type is only known from the importing program's call.
const (
	workspaceMain = `import "sub/dep.mcl" as dep
import "fmt"
print [fmt.printf("é😀 %v", dep.identity($dep.value))] {}
`
	workspaceDepSaved = `import "inner.mcl" as inner
$value = $inner.leaf
func identity($param) { $param }
`
	workspaceDepEdited = `import "inner.mcl" as inner
# Move the binding in the open buffer.
$value = "editor only"
func identity($param) { $param }
`
	workspaceDepRepaired = `import "inner.mcl" as inner
# Move the binding again.

$value = 42
func identity($param) { $param }
`
	workspaceLeafSaved  = "$leaf = true\n"
	workspaceLeafEdited = "# Written on disk\n$leaf = \"new on disk\"\n"
)

type workspaceFixture struct {
	root, main, dep, leaf string
}

func newWorkspaceFixture(t testing.TB) workspaceFixture {
	t.Helper()
	root := filepath.Join(t.TempDir(), "workspace with spaces")
	f := workspaceFixture{
		root: root,
		main: filepath.Join(root, "project", "run.mcl"),
		dep:  filepath.Join(root, "project", "sub", "dep.mcl"),
		leaf: filepath.Join(root, "project", "sub", "inner.mcl"),
	}
	if err := os.MkdirAll(filepath.Dir(f.dep), 0755); err != nil {
		t.Fatal(err)
	}
	for path, text := range f.sources(workspaceDepSaved, workspaceLeafSaved) {
		writeWorkspaceSource(t, path, text)
	}
	return f
}

func (f workspaceFixture) sources(dep, leaf string) map[string]string {
	return map[string]string{f.main: workspaceMain, f.dep: dep, f.leaf: leaf}
}

func writeWorkspaceSource(t testing.TB, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0644); err != nil {
		t.Fatal(err)
	}
}

func workspaceTestURI(path string) string {
	return (&url.URL{Scheme: "file", Path: filepath.ToSlash(path)}).String()
}

func (f workspaceFixture) initialize() string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":"init","method":"initialize","params":{"rootUri":%q}}`, workspaceTestURI(f.root))
}

const workspaceInitialized = `{"jsonrpc":"2.0","method":"initialized","params":{}}`

func TestServeWorkspaceTrace(t *testing.T) {
	f := newWorkspaceFixture(t)
	mainURI, depURI := workspaceTestURI(f.main), workspaceTestURI(f.dep)
	send, receive := serveWorkspaceTrace(t)
	send(t, f.initialize())
	if reply := receive(t); string(reply.ID) != `"init"` || reply.Error != nil || len(reply.Result) == 0 {
		t.Fatalf("initialize: %+v", reply)
	}
	send(t, workspaceInitialized)

	const invalid = workspaceDepEdited + "@\n"
	steps := []struct {
		name, notification, diagnosticsURI, version string
		dep, leaf                                   string
		valueLine, bodyLine, leafLine               int
		typ                                         string
	}{
		{
			name: "saved", notification: openReferenceDocument(mainURI, 1, workspaceMain), diagnosticsURI: mainURI, version: "1",
			dep: workspaceDepSaved, leaf: workspaceLeafSaved, valueLine: 1, bodyLine: 2, typ: "bool",
		},
		{
			name: "open dependency", notification: openReferenceDocument(depURI, 1, workspaceDepSaved), diagnosticsURI: depURI, version: "1",
			dep: workspaceDepSaved, leaf: workspaceLeafSaved, valueLine: 1, bodyLine: 2, typ: "bool",
		},
		{
			name: "unsaved edit", notification: changeReferenceDocument(depURI, 2, workspaceDepEdited), diagnosticsURI: depURI, version: "2",
			dep: workspaceDepEdited, leaf: workspaceLeafSaved, valueLine: 2, bodyLine: 3, typ: "str",
		},
		{
			name: "invalid edit", notification: changeReferenceDocument(depURI, 3, invalid), diagnosticsURI: depURI, version: "3",
			dep: invalid, leaf: workspaceLeafSaved, bodyLine: 3,
		},
		{
			name: "repair", notification: changeReferenceDocument(depURI, 4, workspaceDepRepaired), diagnosticsURI: depURI, version: "4",
			dep: workspaceDepRepaired, leaf: workspaceLeafSaved, valueLine: 3, bodyLine: 4, typ: "int",
		},
		{
			name: "close overlay", notification: fmt.Sprintf(`{"jsonrpc":"2.0","method":"textDocument/didClose","params":{"textDocument":{"uri":%q}}}`, depURI), diagnosticsURI: depURI,
			dep: workspaceDepSaved, leaf: workspaceLeafSaved, valueLine: 1, bodyLine: 2, typ: "bool",
		},
		{
			name: "external disk edit", dep: workspaceDepSaved, leaf: workspaceLeafEdited,
			valueLine: 1, bodyLine: 2, leafLine: 1, typ: "str",
		},
	}
	for _, step := range steps {
		if !t.Run(step.name, func(t *testing.T) {
			if step.notification != "" {
				send(t, step.notification)
				diagnostics := checkDiagnostics(t, receive(t), step.diagnosticsURI, step.version)
				if step.dep == invalid {
					want := sourceRange{Start: position{4, 0}, End: position{4, 1}}
					if len(diagnostics) != 1 || diagnostics[0].Range != want || diagnostics[0].Severity != 1 ||
						!strings.Contains(diagnostics[0].Message, "unrecognized") {
						t.Fatalf("invalid edit diagnostics: %+v", diagnostics)
					}
				} else if len(diagnostics) != 0 {
					t.Fatalf("expected no diagnostics: %+v", diagnostics)
				}
				switch step.name {
				case "invalid edit":
					importer := checkDiagnostics(t, receive(t), mainURI, "1")
					if len(importer) != 1 || importer[0].Range.Start.Line != 0 {
						t.Fatalf("expected dependency error at the import: %+v", importer)
					}
				case "repair":
					if importer := checkDiagnostics(t, receive(t), mainURI, "1"); len(importer) != 0 {
						t.Fatalf("expected repaired dependency to clear importer diagnostics: %+v", importer)
					}
				}
			} else {
				// The previous response has already arrived. No LSP notification
				// follows this change to a transitive, never-opened dependency.
				writeWorkspaceSource(t, f.leaf, step.leaf)
			}

			ctx := context.Background()
			files := f.sources(step.dep, step.leaf)
			fresh, err := analysis.Analyze(ctx, f.main, files)
			if step.dep == invalid {
				if err == nil || fresh != nil {
					t.Fatalf("fresh invalid analysis: result=%v, err=%v", fresh, err)
				}
			} else if err != nil || fresh == nil {
				t.Fatalf("fresh valid analysis: result=%v, err=%v", fresh, err)
			}
			check := func(path string, pos position, want workspaceAnswer) {
				t.Helper()
				if oracle := workspaceOracle(fresh, files, path, pos); oracle != want {
					t.Fatalf("fresh snapshot at %s:%+v = %+v, want %+v", path, pos, oracle, want)
				}
				for _, method := range []string{"definition", "hover"} {
					send(t, referenceQuery(method, method, workspaceTestURI(path), pos.Line, pos.Character))
					reply := receive(t)
					if string(reply.ID) != strconv.Quote(method) {
						t.Fatalf("expected %s response, got %+v", method, reply)
					}
					if method == "definition" && want.declaration.URI != "" {
						checkReferenceLocation(t, reply, want.declaration.URI, want.declaration.Range)
					} else if method == "hover" && want.typ != "" {
						checkReferenceHover(t, reply, want.typ)
					} else {
						checkReferenceNull(t, reply)
					}
				}
			}

			var value, body workspaceAnswer
			if step.typ != "" {
				value = workspaceAnswer{workspaceLocation(f.dep, step.valueLine, 1, 6), step.typ}
				body = workspaceAnswer{workspaceLocation(f.dep, step.bodyLine, 15, 20), step.typ}
			}
			// Last letter of $dep.value, after both a two-byte rune and a
			// surrogate pair; the following column is exactly outside the use.
			check(f.main, position{2, 50}, value)
			check(f.dep, position{step.bodyLine, 25}, body)
			if step.name == "saved" {
				check(f.main, position{2, 40}, workspaceAnswer{}) // before the '$'
				check(f.main, position{2, 51}, workspaceAnswer{}) // after the 'e'
				check(f.main, position{2, 21}, workspaceAnswer{}) // split surrogate pair
				standalone, err := analysis.Analyze(ctx, f.dep, map[string]string{f.dep: step.dep, f.leaf: step.leaf})
				if err != nil || standalone == nil {
					t.Fatalf("standalone dependency analysis: result=%v, err=%v", standalone, err)
				}
				if got := workspaceOracle(standalone, files, f.dep, position{step.bodyLine, 25}); got.typ != "" {
					t.Fatalf("identity has no caller in the standalone dependency, got %+v", got)
				}
			}
			if step.dep == workspaceDepSaved {
				check(f.dep, position{1, 16}, workspaceAnswer{workspaceLocation(f.leaf, step.leafLine, 1, 5), step.typ})
			}
		}) {
			return
		}
	}

	send(t, `{"jsonrpc":"2.0","id":"stop","method":"shutdown"}`)
	if reply := receive(t); string(reply.ID) != `"stop"` || reply.Error != nil || string(reply.Result) != "null" {
		t.Fatalf("shutdown: %+v", reply)
	}
	send(t, `{"jsonrpc":"2.0","method":"exit"}`)
}

func TestServeWorkspaceDependencyDiagnosticIsNotDuplicated(t *testing.T) {
	f := newWorkspaceFixture(t)
	main, dep := workspaceTestURI(f.main), workspaceTestURI(f.dep)
	send, receive := serveWorkspaceTrace(t)
	send(t, f.initialize())
	if reply := receive(t); string(reply.ID) != `"init"` || reply.Error != nil {
		t.Fatalf("initialize: %+v", reply)
	}
	send(t, workspaceInitialized)
	send(t, openReferenceDocument(main, 1, workspaceMain))
	if got := checkDiagnostics(t, receive(t), main, "1"); len(got) != 0 {
		t.Fatalf("unexpected importer diagnostics: %+v", got)
	}
	send(t, openReferenceDocument(dep, 1, workspaceDepSaved))
	if got := checkDiagnostics(t, receive(t), dep, "1"); len(got) != 0 {
		t.Fatalf("unexpected dependency diagnostics: %+v", got)
	}

	send(t, changeReferenceDocument(dep, 2, "$value = $missing\n"))
	got := checkDiagnostics(t, receive(t), dep, "2")
	want := sourceRange{Start: position{0, 9}, End: position{0, 17}}
	if len(got) != 1 || got[0].Range != want || !strings.Contains(got[0].Message, "$missing") {
		t.Fatalf("expected one primary diagnostic at the missing variable: %+v", got)
	}
	if got := checkDiagnostics(t, receive(t), main, "1"); len(got) != 1 || got[0].Range.Start.Line != 0 ||
		!strings.Contains(got[0].Message, "$missing") {
		t.Fatalf("expected the importer to retain its import-anchored diagnostic: %+v", got)
	}
}

func TestServeWorkspaceFindReferences(t *testing.T) {
	f := newWorkspaceFixture(t)
	dep, leaf := workspaceTestURI(f.dep), workspaceTestURI(f.leaf)
	send, receive := serveWorkspaceTrace(t)
	send(t, f.initialize())
	if reply := receive(t); string(reply.ID) != `"init"` || reply.Error != nil {
		t.Fatalf("initialize: %+v", reply)
	}
	send(t, workspaceInitialized)

	query := func(id, uri string, cursor position, want ...location) {
		t.Helper()
		send(t, findReferenceQuery(id, uri, cursor, true))
		checkReferenceLocations(t, receive(t), want...)
	}
	use := workspaceLocation(f.dep, 1, 9, 20)
	query("disk", dep, position{1, 16}, use, workspaceLocation(f.leaf, 0, 1, 5))

	send(t, openReferenceDocument(leaf, 1, "# editor only\n$leaf = true\n"))
	checkDiagnostics(t, receive(t), leaf, "1")
	query("overlay-declaration", leaf, position{1, 1}, use, workspaceLocation(f.leaf, 1, 1, 5))

	send(t, fmt.Sprintf(`{"jsonrpc":"2.0","method":"textDocument/didClose","params":{"textDocument":{"uri":%q}}}`, leaf))
	checkDiagnostics(t, receive(t), leaf, "")
	query("closed", dep, position{1, 16}, use, workspaceLocation(f.leaf, 0, 1, 5))

	// No notification follows this edit to a closed transitive dependency.
	writeWorkspaceSource(t, f.leaf, "# changed on disk\n\n$leaf = true\n")
	query("external-edit", dep, position{1, 16}, use, workspaceLocation(f.leaf, 2, 1, 5))
}

func TestServeWorkspaceReferencesAcrossIndependentPrograms(t *testing.T) {
	root := t.TempDir()
	a, b := filepath.Join(root, "a.mcl"), filepath.Join(root, "b.mcl")
	helper, shared := filepath.Join(root, "helper.mcl"), filepath.Join(root, "shared.mcl")
	const programB = "import \"shared.mcl\" as two\nimport \"helper.mcl\" as lib\nprint [$two.value, $lib.value] {}\n"
	for path, text := range map[string]string{
		a:                                   "import \"shared.mcl\" as one\nimport \"helper.mcl\" as lib\nprint [$one.value, $lib.value] {}\n",
		b:                                   programB,
		helper:                              "import \"shared.mcl\" as dep\n$value = $dep.value\n",
		shared:                              "$value = \"shared\"\n",
		filepath.Join(root, "isolated.mcl"): "$value = \"different declaration\"\n",
		filepath.Join(root, "other.mcl"):    "import \"isolated.mcl\" as one\nprint [$one.value] {}\n",
		filepath.Join(root, "broken.mcl"):   "import \"shared.mcl\" as dep\nprint [$dep.value, $missing] {}\n",
	} {
		writeWorkspaceSource(t, path, text)
	}
	send, receive := serveWorkspaceTrace(t)
	send(t, (workspaceFixture{root: root}).initialize())
	if reply := receive(t); reply.Error != nil {
		t.Fatalf("initialize: %+v", reply)
	}
	useA, useB := workspaceLocation(a, 2, 7, 17), workspaceLocation(b, 2, 7, 17)
	useHelper, decl := workspaceLocation(helper, 1, 9, 19), workspaceLocation(shared, 0, 1, 6)
	query := func(id, filename string, cursor position, include bool, want ...location) {
		t.Helper()
		send(t, findReferenceQuery(id, workspaceTestURI(filename), cursor, include))
		checkReferenceLocations(t, receive(t), want...)
	}
	query("from-a", a, position{2, 9}, true, useA, useB, useHelper, decl)
	query("from-declaration", shared, position{0, 0}, false, useA, useB, useHelper)

	// B's closed file changes which declaration it uses without notifying LSP.
	writeWorkspaceSource(t, b, "import \"isolated.mcl\" as two\nprint [$two.value] {}\n")
	query("after-disk-edit", a, position{2, 9}, false, useA, useHelper)
	bURI := workspaceTestURI(b)
	send(t, openReferenceDocument(bURI, 1, programB))
	checkDiagnostics(t, receive(t), bURI, "1")
	query("overlay-restores-import", a, position{2, 9}, false, useA, useB, useHelper)
	send(t, fmt.Sprintf(`{"jsonrpc":"2.0","method":"textDocument/didClose","params":{"textDocument":{"uri":%q}}}`, bURI))
	checkDiagnostics(t, receive(t), bURI, "")
	query("close-restores-disk", a, position{2, 9}, false, useA, useHelper)
}

func TestServeWorkspaceDefinitionUsesMetadataOverlay(t *testing.T) {
	root := t.TempDir()
	app := filepath.Join(root, "launch.mcl")
	pkg := filepath.Join(root, "pkg")
	export := filepath.Join(pkg, "nested", "export.mcl")
	metadata := filepath.Join(pkg, "metadata.yaml")
	fallback := filepath.Join(pkg, "main.mcl")
	if err := os.MkdirAll(filepath.Dir(export), 0755); err != nil {
		t.Fatal(err)
	}
	writeWorkspaceSource(t, app, "import \"pkg/\" as pkg\nprint [$pkg.value] {}\n")
	writeWorkspaceSource(t, metadata, "main: nested/export.mcl\n")
	writeWorkspaceSource(t, export, "$value = \"selected\"\n")
	writeWorkspaceSource(t, fallback, "$value = \"fallback\"\n")
	metaURI := workspaceTestURI(metadata)
	appURI := workspaceTestURI(app)
	params := fmt.Sprintf(`{"rootUri":%q}`, workspaceTestURI(root))
	replies := serveReferenceSessionWithParams(t, params,
		referenceQuery("saved", "definition", appURI, 1, 8),
		referenceQuery("saved-import", "definition", appURI, 0, 9),
		findReferenceQuery("closed-export", workspaceTestURI(export), position{0, 1}, false),
		openReferenceDocument(metaURI, 1, "main: main.mcl\n"),
		referenceQuery("overlay", "definition", appURI, 1, 8),
		referenceQuery("overlay-import", "definition", appURI, 0, 9),
		findReferenceQuery("old-export", workspaceTestURI(export), position{0, 1}, false),
		openReferenceDocument(strings.Replace(metaURI, "file:///", "file://localhost/", 1), 1, "main: nested/export.mcl\n"),
		referenceQuery("conflicting-overlays", "definition", appURI, 1, 8),
		referenceQuery("conflicting-import", "definition", appURI, 0, 9),
	)
	for id, path := range map[string]string{"saved": export, "overlay": fallback} {
		want := workspaceLocation(path, 0, 1, 6)
		checkReferenceLocation(t, replies[id], want.URI, want.Range)
		checkReferenceLocation(t, replies[id+"-import"], want.URI, sourceRange{})
	}
	checkReferenceLocations(t, replies["closed-export"], workspaceLocation(app, 1, 7, 17))
	checkReferenceLocations(t, replies["old-export"])
	checkReferenceNull(t, replies["conflicting-overlays"])
	checkReferenceNull(t, replies["conflicting-import"])
}

func TestServeWorkspaceDoesNotChooseAmbiguousDefinition(t *testing.T) {
	t.Setenv(mgmtModulePathEnv, "")
	root := t.TempDir()
	sharedDir := filepath.Join(root, "shared")
	if err := os.Mkdir(sharedDir, 0755); err != nil {
		t.Fatal(err)
	}
	shared := filepath.Join(sharedDir, "bindings.mcl")
	writeWorkspaceSource(t, filepath.Join(sharedDir, "metadata.yaml"), "main: bindings.mcl\n")
	const sharedText = "import \"git://example.invalid/pkg\" as dep\n$value = $dep.value\n"
	writeWorkspaceSource(t, shared, sharedText)
	for _, dir := range []string{"a", "b"} {
		project := filepath.Join(root, dir)
		vendored := filepath.Join(project, "vendor", "example.invalid", "pkg")
		if err := os.MkdirAll(vendored, 0755); err != nil {
			t.Fatal(err)
		}
		writeWorkspaceSource(t, filepath.Join(project, "metadata.yaml"), "main: start.mcl\npath: vendor/\n")
		writeWorkspaceSource(t, filepath.Join(project, "start.mcl"), "import \"../shared/\" as shared\nprint [$shared.value] {}\n")
		writeWorkspaceSource(t, filepath.Join(vendored, "metadata.yaml"), "main: export.mcl\n")
		writeWorkspaceSource(t, filepath.Join(vendored, "export.mcl"), "$value = \"same spelling and type\"\n")
	}
	params := fmt.Sprintf(`{"rootUri":%q}`, workspaceTestURI(root))
	sharedURI := workspaceTestURI(shared)
	aURI := workspaceTestURI(filepath.Join(root, "a", "start.mcl"))
	bURI := workspaceTestURI(filepath.Join(root, "b", "start.mcl"))
	replies := serveReferenceSessionWithParams(t, params,
		referenceQuery("a-caller", "definition", aURI, 1, 8),
		referenceQuery("a-import", "definition", aURI, 0, 12),
		referenceQuery("b-caller", "definition", bURI, 1, 8),
		referenceQuery("ambiguous-use", "definition", sharedURI, 1, 10),
		referenceQuery("ambiguous-import", "definition", sharedURI, 0, 14),
		referenceQuery("ambiguous-import-hover", "hover", sharedURI, 0, 14),
		findReferenceQuery("ambiguous-references", sharedURI, position{1, 10}, true),
		openReferenceDocument(workspaceTestURI(filepath.Join(root, "b", "metadata.yaml")), 1, "main: start.mcl\npath: absent/\n"),
		referenceQuery("only-a-resolves", "definition", sharedURI, 1, 10),
		referenceQuery("only-a-import", "definition", sharedURI, 0, 14),
		referenceQuery("only-a-import-hover", "hover", sharedURI, 0, 14),
	)
	sharedDecl := workspaceLocation(shared, 1, 1, 6)
	checkReferenceLocation(t, replies["a-caller"], sharedDecl.URI, sharedDecl.Range)
	checkReferenceLocation(t, replies["a-import"], sharedDecl.URI, sourceRange{})
	checkReferenceLocation(t, replies["b-caller"], sharedDecl.URI, sharedDecl.Range)
	checkReferenceNull(t, replies["ambiguous-use"])
	checkReferenceNull(t, replies["ambiguous-import"])
	checkReferenceNull(t, replies["ambiguous-import-hover"])
	checkReferenceLocations(t, replies["ambiguous-references"])
	aExport := workspaceLocation(filepath.Join(root, "a", "vendor", "example.invalid", "pkg", "export.mcl"), 0, 1, 6)
	checkReferenceLocation(t, replies["only-a-resolves"], aExport.URI, aExport.Range)
	checkReferenceLocation(t, replies["only-a-import"], aExport.URI, sourceRange{})
	checkDocumentationHover(t, sharedText, replies["only-a-import-hover"], "markdown", "git://example.invalid/pkg",
		filepath.Join(root, "a", "vendor", "example.invalid", "pkg", "export.mcl"), "`value` (`variable`)")
}

func TestServeWorkspaceCallableReferences(t *testing.T) {
	f := newWorkspaceFixture(t)
	main, dep := workspaceTestURI(f.main), workspaceTestURI(f.dep)
	writeWorkspaceSource(t, f.main, `import "sub/dep.mcl" as dep
if "é😀" == dep . decorate("text") { include dep . widget
}
include dep.widget as visible
`)
	const saved = `func decorate($input str) str { $input }
class widget {
	print "widget" {}
}
`
	writeWorkspaceSource(t, f.dep, saved)

	send, receive := serveWorkspaceTrace(t)
	send(t, f.initialize())
	if reply := receive(t); string(reply.ID) != `"init"` || reply.Error != nil {
		t.Fatalf("initialize: %+v", reply)
	}
	send(t, workspaceInitialized)

	query := func(id, uri string, cursor position, includeDeclaration bool, want ...location) {
		t.Helper()
		send(t, findReferenceQuery(id, uri, cursor, includeDeclaration))
		checkReferenceLocations(t, receive(t), want...)
	}
	call := workspaceLocation(f.main, 1, 12, 26) // After a BMP character and a surrogate pair.
	include := workspaceLocation(f.main, 1, 45, 57)
	aliasedInclude := workspaceLocation(f.main, 3, 8, 18)
	query("saved", main, position{1, 18}, true, call, workspaceLocation(f.dep, 0, 5, 13))

	send(t, openReferenceDocument(dep, 1, "# editor only\n\n"+saved))
	checkDiagnostics(t, receive(t), dep, "1")
	functionDecl := workspaceLocation(f.dep, 2, 5, 13)
	classDecl := workspaceLocation(f.dep, 3, 6, 12)

	query("qualified-call", main, position{1, 15}, true, call, functionDecl) // Inside spaced qualification.
	query("function-declaration", dep, position{2, 5}, false, call)
	query("qualified-include", main, position{1, 56}, true, include, aliasedInclude, classDecl)
	query("class-declaration", dep, position{3, 6}, true, include, aliasedInclude, classDecl)
	query("include-no-declaration", main, position{3, 9}, false, include, aliasedInclude)
	query("include-alias", main, position{3, 22}, true)
	query("split-surrogate", main, position{1, 6}, true)

	for _, tc := range []struct {
		id     string
		cursor position
		decl   location
	}{
		{"call", call.Range.Start, functionDecl},
		{"include", include.Range.Start, classDecl},
	} {
		send(t, referenceQuery(tc.id+"-definition", "definition", main, tc.cursor.Line, tc.cursor.Character))
		checkReferenceLocation(t, receive(t), tc.decl.URI, tc.decl.Range)
		send(t, referenceQuery(tc.id+"-hover", "hover", main, tc.cursor.Line, tc.cursor.Character))
		checkReferenceNull(t, receive(t))
	}
}

// Use a single live transport so the on-disk change occurs between requests
// without a new server instance or a client-side file change notification.
func serveWorkspaceTrace(t *testing.T) (send func(*testing.T, string), receive func(*testing.T) testReply) {
	t.Helper()
	client, server := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		err := Serve(ctx, "", server, server, nil)
		_ = server.Close()
		done <- err
	}()
	t.Cleanup(func() {
		defer cancel()
		if t.Failed() {
			cancel()
		}
		_ = client.Close()
		if err := <-done; err != nil && !t.Failed() {
			t.Error(err)
		}
	})
	reader := bufio.NewReader(client)
	return func(t *testing.T, body string) {
		t.Helper()
		if err := client.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
			t.Fatal(err)
		}
		if _, err := fmt.Fprintf(client, "Content-Length: %d\r\n\r\n%s", len(body), body); err != nil {
			t.Fatal(err)
		}
	}, func(t *testing.T) testReply { return readWorkspaceReply(t, reader) }
}

func readWorkspaceReply(t testing.TB, reader *bufio.Reader) testReply {
	t.Helper()
	data, err := readFrame(reader)
	if err != nil {
		t.Fatal(err)
	}
	var reply testReply
	if err := json.Unmarshal(data, &reply); err != nil || reply.JSONRPC != "2.0" {
		t.Fatalf("bad reply %q: %v", data, err)
	}
	return reply
}

type workspaceAnswer struct {
	declaration location
	typ         string
}

func workspaceLocation(path string, line, start, end int) location {
	return referenceLocation(workspaceTestURI(path), line, start, end)
}

// Convert the oracle's byte offsets with the standard library, independently
// of the server's coordinate and source selection code. The trace uses LF.
func workspaceOracle(result *analysis.Result, files map[string]string, path string, pos position) workspaceAnswer {
	if result == nil {
		return workspaceAnswer{}
	}
	text := files[path]
	line := text
	for range pos.Line {
		var ok bool
		if _, line, ok = strings.Cut(line, "\n"); !ok {
			return workspaceAnswer{}
		}
	}
	base := len(text) - len(line)
	line, _, _ = strings.Cut(line, "\n")
	units := utf16.Encode([]rune(line))
	prefix := string(utf16.Decode(units[:min(pos.Character, len(units))]))
	if !strings.HasPrefix(line, prefix) { // A partial surrogate does not match.
		return workspaceAnswer{}
	}
	ref, ok := result.Lookup(path, base+len(prefix))
	if !ok {
		return workspaceAnswer{}
	}
	answer := workspaceAnswer{typ: ref.Type}
	if span := ref.Declaration; span.Path != "" {
		at := func(offset int) position {
			prefix := files[span.Path][:offset]
			column := prefix[strings.LastIndexByte(prefix, '\n')+1:]
			return position{strings.Count(prefix, "\n"), len(utf16.Encode([]rune(column)))}
		}
		answer.declaration = location{URI: workspaceTestURI(span.Path), Range: sourceRange{Start: at(span.Start), End: at(span.End)}}
	}
	return answer
}

// BenchmarkWorkspace measures logical sessions in one process, not process
// startup or a cold OS cache. The RPC cases dispatch real JSON-RPC bodies and
// include the server's framed writes, but not client transport or decoding.
// The analysis cases measure discovery separately from one compiler candidate.
func BenchmarkWorkspace(b *testing.B) {
	f := newWorkspaceFixture(b)
	ctx := context.Background()
	mainURI, depURI := workspaceTestURI(f.main), workspaceTestURI(f.dep)
	query := []byte(referenceQuery("hover", "hover", mainURI, 2, 50))
	cold := [][]byte{
		[]byte(f.initialize()),
		[]byte(workspaceInitialized),
		[]byte(openReferenceDocument(mainURI, 1, workspaceMain)),
		query,
	}
	variants := [...]string{workspaceDepEdited, workspaceDepRepaired}
	variantTypes := [...]string{"str", "int"}
	dispatch := func(b *testing.B, s *server, bodies ...[]byte) {
		for _, body := range bodies {
			if exit, err := s.handle(ctx, body); err != nil || exit {
				b.Fatalf("dispatch: exit=%t, err=%v", exit, err)
			}
		}
	}
	b.Run("ColdFirstHover", func(b *testing.B) {
		var out bytes.Buffer
		out.Grow(1024)
		b.ReportAllocs()
		for b.Loop() {
			out.Reset()
			s := server{out: &out, documents: make(map[string]openDocument)}
			dispatch(b, &s, cold...)
		}
		checkWorkspaceBenchmarkHover(b, &out, 2, "bool") // Initialize and open diagnostics precede hover.
	})
	b.Run("EditToHover", func(b *testing.B) {
		var out bytes.Buffer
		out.Grow(1024)
		s := server{out: &out, documents: make(map[string]openDocument)}
		dispatch(b, &s, cold...)
		dispatch(b, &s, []byte(openReferenceDocument(depURI, 1, workspaceDepSaved)), query)
		// Preencode both edit bodies except for their increasing LSP versions.
		prefix := fmt.Sprintf(`{"jsonrpc":"2.0","method":"textDocument/didChange","params":{"textDocument":{"uri":%q,"version":`, depURI)
		var suffixes [len(variants)]string
		for i, text := range variants {
			suffixes[i] = fmt.Sprintf(`},"contentChanges":[{"text":%q}]}}`, text)
		}
		edit := make([]byte, len(prefix), len(prefix)+20+max(len(suffixes[0]), len(suffixes[1])))
		copy(edit, prefix)
		version := int64(2)
		b.ReportAllocs()
		for b.Loop() {
			out.Reset()
			body := strconv.AppendInt(edit, version, 10)
			body = append(body, suffixes[version%2]...)
			dispatch(b, &s, body, query)
			version++
		}
		checkWorkspaceBenchmarkHover(b, &out, 1, variantTypes[(version-1)%2]) // Edit diagnostics precede hover.
	})
	offset := strings.Index(workspaceMain, "$dep.value")
	b.Run("AnalyzeSaved", func(b *testing.B) {
		benchmarkWorkspaceAnalysis(b, f, f.main, offset, workspaceBenchmarkCase{map[string]string{f.main: workspaceMain}, "bool"})
	})
	b.Run("AnalyzeOverlay", func(b *testing.B) {
		benchmarkWorkspaceAnalysis(b, f, f.main, offset,
			workspaceBenchmarkCase{map[string]string{f.main: workspaceMain, f.dep: variants[0]}, variantTypes[0]},
			workspaceBenchmarkCase{map[string]string{f.main: workspaceMain, f.dep: variants[1]}, variantTypes[1]},
		)
	})
}

// BenchmarkProvisionerWorkspace measures full reanalysis of a shipped project
// that imports both a local module and the embedded provisioner. No deploy is
// built or run. The edit is only an editor overlay on the handoff module.
func BenchmarkProvisionerWorkspace(b *testing.B) {
	root, err := filepath.Abs("../../examples/lang/provisioner-remote")
	if err != nil {
		b.Fatal(err)
	}
	f := workspaceFixture{root: root, main: filepath.Join(root, "main.mcl"), dep: filepath.Join(root, "handoff", "main.mcl")}
	read := func(path string) string {
		text, err := os.ReadFile(path)
		if err != nil {
			b.Fatal(err)
		}
		return string(text)
	}
	mainText := read(f.main)
	edited := "# unsaved edit\n" + read(f.dep)
	const use = "remote:done $name"
	start := strings.Index(edited, use)
	if start < 0 {
		b.Fatalf("missing variable use %q in %s", use, f.dep)
	}
	benchmarkWorkspaceAnalysis(b, f, f.dep, start+len("remote:done "), workspaceBenchmarkCase{
		overlays: map[string]string{f.main: mainText, f.dep: edited},
		typ:      "str",
	})
}

func checkWorkspaceBenchmarkHover(b *testing.B, out *bytes.Buffer, preceding int, want string) {
	b.Helper()
	reader := bufio.NewReader(out)
	for range preceding {
		if reply := readWorkspaceReply(b, reader); reply.Error != nil {
			b.Fatalf("unexpected error: %+v", reply)
		}
	}
	reply := readWorkspaceReply(b, reader)
	var got hover
	if err := json.Unmarshal(reply.Result, &got); err != nil || reply.Error != nil || string(reply.ID) != `"hover"` || got.Contents.Value != want {
		b.Fatalf("expected hover %q, got %+v (%s)", want, reply, reply.Result)
	}
}

type workspaceBenchmarkCase struct {
	overlays map[string]string
	typ      string
}

func benchmarkWorkspaceAnalysis(b *testing.B, f workspaceFixture, queryPath string, offset int, cases ...workspaceBenchmarkCase) {
	ctx := context.Background()
	var discovery, input, parse, scope, unify, index time.Duration
	var workspace workspaceIndex
	roots := []string{f.root}
	var result *analysis.Result
	i := 0
	b.ReportAllocs()
	for b.Loop() {
		var timings analysis.Timings
		var err error
		start := time.Now()
		view := workspace.candidates(ctx, roots, "", cases[i%len(cases)].overlays, nil, queryPath)
		if view == nil {
			b.Fatal("workspace discovery returned no inputs")
		}
		compiler := analysis.NewWorkspaceSnapshot(view.root, view.sources, view.blocked)
		discovery += time.Since(start)
		result, err = compiler.Analyze(ctx, f.main, &timings)
		if err != nil {
			b.Fatal(err)
		}
		i++
		input += timings.Input
		parse += timings.Parse
		scope += timings.Scope
		unify += timings.Unify
		index += timings.Index
	}
	if result == nil {
		b.Fatal("no workspace analysis result")
	}
	if ref, ok := result.Lookup(queryPath, offset); !ok || ref.Type != cases[(i-1)%len(cases)].typ {
		b.Fatalf("unexpected final analysis reference: %+v, found=%t", ref, ok)
	}
	b.ReportMetric(float64(discovery.Nanoseconds())/float64(b.N), "discovery-ns/op")
	b.ReportMetric(float64(input.Nanoseconds())/float64(b.N), "input-ns/op")
	b.ReportMetric(float64(parse.Nanoseconds())/float64(b.N), "parse-ns/op")
	b.ReportMetric(float64(scope.Nanoseconds())/float64(b.N), "scope-ns/op")
	b.ReportMetric(float64(unify.Nanoseconds())/float64(b.N), "unify-ns/op")
	b.ReportMetric(float64(index.Nanoseconds())/float64(b.N), "index-ns/op")
}

func TestServeWorkspaceImportPathDefinitionHandoff(t *testing.T) {
	const provisioner = "lang/core/embedded/provisioner/"
	top, err := os.ReadFile("../core/embedded/provisioner/top.mcl")
	if err != nil {
		t.Fatal(err)
	}
	prefix, _, ok := strings.Cut(string(top), `import "handoff/"`)
	if !ok {
		t.Fatal(`provisioner top.mcl no longer imports "handoff/"`)
	}
	root := t.TempDir()
	main := workspaceTestURI(putDiscoveryInput(t, root, provisioner+"top.mcl", string(top)))
	handoff := putDiscoveryInput(t, root, provisioner+"handoff/main.mcl", "class host($name str) {}\n")
	putDiscoveryInput(t, root, provisioner+"handoff.mcl", "class host($name str) {}\n")
	send, receive := serveWorkspaceTrace(t)
	send(t, (workspaceFixture{root: root}).initialize())
	if reply := receive(t); reply.Error != nil {
		t.Fatalf("initialize: %+v", reply)
	}
	line := strings.Count(prefix, "\n")
	send(t, referenceQuery("handoff", "definition", main, line, 12))
	checkReferenceLocation(t, receive(t), workspaceTestURI(handoff), sourceRange{})
	if err := os.Remove(handoff); err != nil {
		t.Fatal(err)
	}
	send(t, referenceQuery("missing-handoff", "definition", main, line, 12))
	checkReferenceNull(t, receive(t))
}

func TestServeWorkspaceImportPathDefinitionConfinement(t *testing.T) {
	root, external := t.TempDir(), t.TempDir()
	outside := putDiscoveryInput(t, external, "main.mcl", "$value = true\n")
	putDiscoveryInput(t, root, "actual.mcl", "$value = true\n")
	putDiscoveryInput(t, root, "pkg/main.mcl", "$value = false\n")
	putDiscoveryInput(t, root, "pkg/metadata.yaml", "main: absent.mcl\n")
	putDiscoveryInput(t, root, "blocked/main.mcl", "$value = false\n")
	if err := os.Symlink(outside, filepath.Join(root, "blocked", "metadata.yaml")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(external, filepath.Join(root, "linked")); err != nil {
		t.Fatal(err)
	}
	main := workspaceTestURI(putDiscoveryInput(t, root, "app.mcl", `import "actual.mcl" as actual
import "missing.mcl"
import "pkg/"
import "blocked/"
import "linked/"
$path = "actual.mcl"
# import "actual.mcl"
`))
	params := fmt.Sprintf(`{"rootUri":%q}`, workspaceTestURI(root))
	replies := serveReferenceSessionWithParams(t, params,
		referenceQuery("file", "definition", main, 0, 10),
		referenceQuery("alias", "definition", main, 0, 25),
		referenceQuery("missing", "definition", main, 1, 10),
		referenceQuery("missing-main", "definition", main, 2, 9),
		referenceQuery("blocked-metadata", "definition", main, 3, 10),
		referenceQuery("linked-directory", "definition", main, 4, 10),
		referenceQuery("ordinary-string", "definition", main, 5, 12),
		referenceQuery("comment", "definition", main, 6, 12),
	)
	checkReferenceLocation(t, replies["file"], workspaceTestURI(filepath.Join(root, "actual.mcl")), sourceRange{})
	for _, id := range []string{"alias", "missing", "missing-main", "blocked-metadata", "linked-directory", "ordinary-string", "comment"} {
		checkReferenceNull(t, replies[id])
	}
}

func TestServeLooseImportPathDefinitionUsesOnlyOpenFiles(t *testing.T) {
	t.Setenv(mgmtModulePathEnv, "")
	root := t.TempDir()
	dependency := strings.Replace(workspaceTestURI(putDiscoveryInput(t, root, "child/main.mcl", "$value = true\n")), "file:///", "file://localhost/", 1)
	main := workspaceTestURI(filepath.Join(root, "top.mcl"))
	const importer = "import \"child/\" as child\n@\n"
	replies := serveReferenceSession(t,
		openReferenceDocument(main, 1, importer),
		referenceQuery("no-disk-authority", "definition", main, 0, 10),
		referenceQuery("no-disk-hover", "hover", main, 0, 10),
		openReferenceDocument(dependency, 1, "$value = false\n"),
		referenceQuery("open-module", "definition", main, 0, 10),
		referenceQuery("open-module-hover", "hover", main, 0, 10),
	)
	checkReferenceNull(t, replies["no-disk-authority"])
	checkReferenceNull(t, replies["no-disk-hover"])
	checkReferenceLocation(t, replies["open-module"], dependency, sourceRange{})
	checkDocumentationHover(t, importer, replies["open-module-hover"], "markdown", "child/", filepath.Join(root, "child", "main.mcl"), "`value` (`variable`)")
}
