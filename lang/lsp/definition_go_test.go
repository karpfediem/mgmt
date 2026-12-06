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
// to the original author, James Shubin, additional permission to update this
// additional permission if he deems it necessary to achieve the goals of this
// additional permission.

package lsp

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"
)

const printfSource = "lang/core/fmt/printf.go"

func TestServeGoCatalogDefinitions(t *testing.T) {
	const program = `import "fmt" as format
import "os" as system
$size = len("abc")
$family = $system.family_redhat
$text = "é😀" + format.printf("%s", "value")
file "/tmp/catalog-test" {
    path => "/tmp/catalog-test",
    Meta:hidden => true,
}
$other = "format.printf"
`
	workspace := t.TempDir()
	main := filepath.Join(workspace, "main.mcl")
	writeWorkspaceSource(t, main, program)
	uri := workspaceTestURI(main)
	source := t.TempDir()
	printf := copyGoDefinitionSource(t, source, printfSource, "funcs.ModuleRegister(ModuleName, PrintfFuncName,")
	lenFunc := copyGoDefinitionSource(t, source, "lang/core/len.go", `simple.Register("len",`)
	family := copyGoDefinitionSource(t, source, "lang/core/os/family.go", `vars.ModuleRegister(ModuleName, "family_redhat",`)
	resource := copyGoDefinitionSource(t, source, "engine/resources/file.go", "type FileRes struct {")
	field := goDefinitionWant(t, source, "engine/resources/file.go", "Path string `lang:")
	meta := copyGoDefinitionSource(t, source, "engine/metaparams.go", "Hidden bool `yaml:")

	t.Setenv(mgmtSourceDirEnv, source)
	queries := []struct {
		id   string
		line int
		word string
		want location
	}{
		{"module-import", 0, "fmt", printf},
		{"module-alias", 0, "format", printf},
		{"module-use", 4, "format", printf},
		{"member-function", 4, "printf", printf},
		{"member-variable", 3, "family_redhat", family},
		{"builtin", 2, "len", lenFunc},
		{"resource", 5, "file", resource},
		{"field", 6, "path", field},
		{"meta-field", 7, "hidden", meta},
		{"string", 9, "printf", location{}},
	}
	lines := strings.Split(program, "\n")
	var requests []string
	for _, query := range queries {
		line := lines[query.line]
		at := strings.Index(line, query.word)
		character := len(utf16.Encode([]rune(line[:at+1])))
		requests = append(requests, referenceQuery(query.id, "definition", uri, query.line, character))
	}
	for _, mode := range []struct {
		name, params string
		messages     []string
	}{
		{"open document without workspace", `{}`, append([]string{openReferenceDocument(uri, 1, program)}, requests...)},
		{"closed document in workspace", fmt.Sprintf(`{"rootUri":%q}`, workspaceTestURI(workspace)), requests},
	} {
		t.Run(mode.name, func(t *testing.T) {
			replies := serveReferenceSessionWithParams(t, mode.params, mode.messages...)
			for _, query := range queries {
				if query.want.URI == "" {
					checkReferenceNull(t, replies[query.id])
					continue
				}
				checkReferenceLocation(t, replies[query.id], query.want.URI, query.want.Range)
			}
		})
	}
}

func TestServeGoCatalogDefinitionsRequireMatchingExplicitSources(t *testing.T) {
	const program = "import \"fmt\" as format\n$text = format.printf(\"%s\", \"value\")\n"
	matching := t.TempDir()
	copyGoDefinitionSource(t, matching, printfSource, "funcs.ModuleRegister(ModuleName, PrintfFuncName,")
	// The retired checkout settings must not opt in, even with exact contents.
	t.Setenv("MCL_USE_MGMT_CHECKOUT", "true")
	t.Setenv("MCL_MGMT_CHECKOUT_ROOT", matching)

	wrong := t.TempDir()
	copyGoDefinitionSource(t, wrong, printfSource, "funcs.ModuleRegister(ModuleName, PrintfFuncName,")
	wrongFile := filepath.Join(wrong, filepath.FromSlash(printfSource))
	data, err := os.ReadFile(wrongFile)
	if err != nil {
		t.Fatal(err)
	}
	// Leave the path and registration line intact; the wrong version of an
	// otherwise plausible source file must still be rejected.
	writeWorkspaceSource(t, wrongFile, string(data)+"\n// Not the source recorded in the catalog.\n")

	outside := t.TempDir()
	if err := os.Symlink(filepath.Join(matching, "lang"), filepath.Join(outside, "lang")); err != nil {
		t.Fatal(err)
	}
	uri := workspaceTestURI(filepath.Join(t.TempDir(), "main.mcl"))
	for _, mode := range []struct{ name, root string }{
		{"unset", ""},
		{"missing", filepath.Join(matching, "missing")},
		{"wrong version", wrong},
		{"escaping symlink", outside},
	} {
		t.Run(mode.name, func(t *testing.T) {
			t.Setenv(mgmtSourceDirEnv, mode.root)
			replies := serveReferenceSession(t,
				openReferenceDocument(uri, 1, program),
				referenceQuery("import", "definition", uri, 0, 9),
				referenceQuery("member", "definition", uri, 1, 17),
			)
			checkReferenceNull(t, replies["import"])
			checkReferenceNull(t, replies["member"])
		})
	}
}

func TestServeEmbeddedCheckoutImportDefinitions(t *testing.T) {
	const dir = "lang/core/embedded/provisioner/"
	const program = "import \"embedded/provisioner\" as prov\n$value = $unbound\n"
	checkoutSource := func(name string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join("..", "..", dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	metadata, main := checkoutSource("metadata.yaml"), checkoutSource("main.mcl")
	matching := t.TempDir()
	putDiscoveryInput(t, matching, dir+"metadata.yaml", metadata)
	entry := putDiscoveryInput(t, matching, dir+"main.mcl", main)
	missing := t.TempDir()
	putDiscoveryInput(t, missing, dir+"metadata.yaml", metadata)
	wrongMain := t.TempDir()
	putDiscoveryInput(t, wrongMain, dir+"metadata.yaml", metadata)
	putDiscoveryInput(t, wrongMain, dir+"main.mcl", main+"\n# Different revision.\n")
	wrongMetadata := t.TempDir()
	putDiscoveryInput(t, wrongMetadata, dir+"metadata.yaml", "main: other.mcl\n")
	putDiscoveryInput(t, wrongMetadata, dir+"main.mcl", main)
	putDiscoveryInput(t, wrongMetadata, dir+"other.mcl", main)
	escaping := t.TempDir()
	if err := os.Symlink(filepath.Join(matching, "lang"), filepath.Join(escaping, "lang")); err != nil {
		t.Fatal(err)
	}

	workspace := t.TempDir()
	importer := workspaceTestURI(putDiscoveryInput(t, workspace, "main.mcl", program))
	putDiscoveryInput(t, workspace, "modules/embedded/provisioner/main.mcl", "$value = true\n")
	params := fmt.Sprintf(`{"rootUri":%q}`, workspaceTestURI(workspace))
	for _, mode := range []struct{ name, root string }{
		{"matching", matching},
		{"unset", ""},
		{"missing entry", missing},
		{"wrong entry", wrongMain},
		{"wrong metadata", wrongMetadata},
		{"escaping symlink", escaping},
	} {
		t.Run(mode.name, func(t *testing.T) {
			t.Setenv(mgmtSourceDirEnv, mode.root)
			reply := serveReferenceSessionWithParams(t, params, referenceQuery("import", "definition", importer, 0, 20))["import"]
			if mode.root == matching {
				checkReferenceLocation(t, reply, workspaceTestURI(entry), sourceRange{})
			} else {
				checkReferenceNull(t, reply)
			}
		})
	}
}

func TestServeGoCatalogDefinitionsPreferProjectDeclarations(t *testing.T) {
	const main = "import \"project.mcl\" as fmt\nfunc len($input str) str { $input }\n$text = fmt.printf(\"value\")\n$shadow = len(\"value\")\n"
	const project = "func printf($input str) str { $input }\n"
	source := t.TempDir()
	copyGoDefinitionSource(t, source, printfSource, "funcs.ModuleRegister(ModuleName, PrintfFuncName,")
	copyGoDefinitionSource(t, source, "lang/core/len.go", `simple.Register("len",`)
	t.Setenv(mgmtSourceDirEnv, source)
	workspace := t.TempDir()
	mainURI := workspaceTestURI(filepath.Join(workspace, "main.mcl"))
	projectURI := workspaceTestURI(filepath.Join(workspace, "project.mcl"))
	replies := serveReferenceSession(t,
		openReferenceDocument(projectURI, 1, project),
		openReferenceDocument(mainURI, 1, main),
		referenceQuery("member", "definition", mainURI, 2, 14),
		referenceQuery("shadowed-builtin", "definition", mainURI, 3, 11),
		changeReferenceDocument(mainURI, 2, "$str = len(\"x\")\n@\nfunc len($input str) str { $input }\n"),
		referenceQuery("broken-shadow", "definition", mainURI, 0, 8),
	)
	want := referenceLocation(projectURI, 0, 5, 11)
	checkReferenceLocation(t, replies["member"], want.URI, want.Range)
	want = referenceLocation(mainURI, 1, 5, 8)
	checkReferenceLocation(t, replies["shadowed-builtin"], want.URI, want.Range)
	checkReferenceNull(t, replies["broken-shadow"])
}

// The test checkout is the source used to generate the native catalog. Copy
// only the particular upstream files the client may open into an explicit root.
func copyGoDefinitionSource(t *testing.T, root, sourceFile, marker string) location {
	t.Helper()
	relative := filepath.FromSlash(sourceFile)
	data, err := os.ReadFile(filepath.Join("..", "..", relative))
	if err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(root, relative)
	if err := os.MkdirAll(filepath.Dir(name), 0755); err != nil {
		t.Fatal(err)
	}
	writeWorkspaceSource(t, name, string(data))
	return goDefinitionWant(t, root, sourceFile, marker)
}

func goDefinitionWant(t *testing.T, root, sourceFile, marker string) location {
	t.Helper()
	name := filepath.Join(root, filepath.FromSlash(sourceFile))
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	for row, line := range strings.Split(string(data), "\n") {
		if strings.Contains(line, marker) {
			line = strings.TrimSuffix(line, "\r")
			return workspaceLocation(name, row, 0, len(utf16.Encode([]rune(line))))
		}
	}
	t.Fatalf("no source declaration %q in %s", marker, name)
	return location{}
}
