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
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestServeSystemImportDoesNotResolveWorkspacePaths(t *testing.T) {
	root, modules := t.TempDir(), t.TempDir()
	t.Setenv(mgmtModulePathEnv, modules)
	checkout := t.TempDir()
	t.Setenv(mgmtSourceDirEnv, checkout)
	parent := copyGoDefinitionSource(t, checkout, "lang/core/res/remote/parent.go", "funcs.ModuleRegister(coreres.ModuleName")
	dirEntry := putDiscoveryInput(t, root, "src/team/tools/entry.mcl", "$from_dir = true\n")
	putDiscoveryInput(t, root, "src/team/tools/metadata.yaml", "main: entry.mcl\n")
	putDiscoveryInput(t, root, "src/team/tools/main.mcl", "$shadow = true\n")
	fileEntry := putDiscoveryInput(t, root, "src/team/tools.mcl", "$from_file = true\n")
	putDiscoveryInput(t, root, "metadata.yaml", "main: src/app.mcl\n")
	putDiscoveryInput(t, modules, "team/tools/metadata.yaml", "main: main.mcl\n")
	putDiscoveryInput(t, modules, "team/tools/main.mcl", "$shadow = true\n")
	for _, root := range []string{filepath.Join(root, "src"), modules} {
		putDiscoveryInput(t, root, "res/remote/metadata.yaml", "main: main.mcl\n")
		putDiscoveryInput(t, root, "res/remote/main.mcl", "func shadow() { false }\n")
		putDiscoveryInput(t, root, "res/remote.mcl", "func shadow() { false }\n")
	}

	main := workspaceTestURI(filepath.Join(root, "src", "app.mcl"))
	send, receive := compilerDiagnosticSession(t, root)
	send(t, openReferenceDocument(main, 1, "import \"team/tools\" as tools\n$value = $tools.shadow\n"))
	reply := receive(t)
	expectCompilerDiagnostic(t, reply, main, "1", "system import of `team/tools` failed", "could not find any non-empty scope")
	checkMissingRemoteModuleMarker(t, reply, "")
	send(t, referenceQuery("unknown-import", "definition", main, 0, 13))
	checkReferenceNull(t, receive(t))
	send(t, referenceQuery("unknown-member", "definition", main, 1, 18))
	checkReferenceNull(t, receive(t))
	send(t, completionQuery("unknown-members", main, position{1, len("$value = $tools.")}))
	absentCompletions(t, completionTestItems(t, receive(t)), "from_dir", "from_file", "shadow")
	send(t, completionQuery("explicit-local-paths", main, position{0, len(`import "team/tools`)}))
	paths := completionTestItems(t, receive(t))
	needCompletionItem(t, paths, "team/tools/", completionFolder)
	needCompletionItem(t, paths, "team/tools.mcl", completionFile)
	absentCompletions(t, paths, "team/tools")

	for _, local := range []struct {
		version int
		name    string
		member  string
		entry   string
	}{
		{2, "team/tools/", "from_dir", dirEntry},
		{3, "team/tools.mcl", "from_file", fileEntry},
	} {
		text := fmt.Sprintf("import %q as tools\n$value = $tools.%s\n", local.name, local.member)
		send(t, changeReferenceDocument(main, local.version, text))
		expectCompilerDiagnosticsClear(t, receive(t), main, fmt.Sprint(local.version))
		send(t, referenceQuery("local-import", "definition", main, 0, 13))
		checkReferenceLocation(t, receive(t), workspaceTestURI(local.entry), sourceRange{})
		send(t, completionQuery("local-members", main, position{1, len("$value = $tools.")}))
		items := completionTestItems(t, receive(t))
		needCompletionItem(t, items, local.member, completionVariable)
		absentCompletions(t, items, "shadow")
	}

	send(t, changeReferenceDocument(main, 4, "import \"res/remote\" as builtin\n$value str = builtin.parent()\n"))
	expectCompilerDiagnosticsClear(t, receive(t), main, "4")
	send(t, referenceQuery("registered-import", "definition", main, 0, 13))
	checkReferenceLocation(t, receive(t), parent.URI, parent.Range)
	send(t, completionQuery("registered-members", main, position{1, len("$value str = builtin.")}))
	items := completionTestItems(t, receive(t))
	needCompletionItem(t, items, "parent", completionFunction)
	absentCompletions(t, items, "shadow")
}

func TestServeModulePathOverridesDefaultAndIgnoresClientConfiguration(t *testing.T) {
	root, external := t.TempDir(), t.TempDir()
	t.Setenv(mgmtModulePathEnv, external)
	main := workspaceTestURI(filepath.Join(root, "app.mcl"))
	const module = "example.test/sample/component/"
	putDiscoveryInput(t, root, "modules/"+module+"metadata.yaml", "main: main.mcl\n")
	putDiscoveryInput(t, root, "modules/"+module+"main.mcl", "$value = true\n$project = true\n")
	putDiscoveryInput(t, external, module+"metadata.yaml", "main: main.mcl\n")
	outside := putDiscoveryInput(t, external, module+"main.mcl", "$value = true\n$disk = true\n")
	outsideURI := workspaceTestURI(outside)
	send, receive := serveWorkspaceTrace(t)
	send(t, fmt.Sprintf(`{"jsonrpc":"2.0","id":"init","method":"initialize","params":{"rootUri":%q,"initializationOptions":{"moduleRoots":["modules"]}}}`, workspaceTestURI(root)))
	if reply := receive(t); reply.Error != nil || string(reply.ID) != `"init"` {
		t.Fatalf("initialize: %+v", reply)
	}
	send(t, openReferenceDocument(main, 1, "import \"https://example.test/sample/component\" as component\nif $component.value {}\n"))
	expectCompilerDiagnosticsClear(t, receive(t), main, "1")
	send(t, openReferenceDocument(outsideURI, 2, "# overlay\n$value = \"wrong type\"\n$overlay = true\n"))
	expectCompilerDiagnosticsClear(t, receive(t), outsideURI, "2")
	expectCompilerDiagnostic(t, receive(t), main, "1", "type error", "bool", "str")

	send(t, `{"jsonrpc":"2.0","method":"workspace/didChangeConfiguration","params":{"settings":{"mcl":{"moduleRoots":["modules"]}}}}`)
	send(t, referenceQuery("external", "definition", main, 1, 16))
	checkReferenceLocation(t, receive(t), outsideURI, referenceLocation(outsideURI, 1, 1, 6).Range)
	send(t, referenceQuery("external-import", "definition", main, 0, 12))
	checkReferenceLocation(t, receive(t), outsideURI, sourceRange{})
	send(t, completionQuery("external-completion", main, position{1, 14}))
	items := completionTestItems(t, receive(t))
	needCompletionItem(t, items, "overlay", completionVariable)
	absentCompletions(t, items, "project", "disk")
}

func TestServeModulePathEnvironmentAndMetadata(t *testing.T) {
	modules := filepath.Join(t.TempDir(), "cache"+string(os.PathListSeparator)+"single")
	t.Setenv(mgmtModulePathEnv, modules)
	module := "example.test/sample/component/"
	putDiscoveryInput(t, modules, module+"metadata.yaml", "main: src/custom.mcl\npath: deps/\n")
	declaration := putDiscoveryInput(t, modules, module+"src/custom.mcl", "import \"https://example.test/leaf\" as leaf\n$value = $leaf.enabled\n")
	putDiscoveryInput(t, modules, module+"deps/example.test/leaf/metadata.yaml", "main: main.mcl\n")
	putDiscoveryInput(t, modules, module+"deps/example.test/leaf/main.mcl", "$enabled = \"metadata fallback\"\n")
	staged := putDiscoveryInput(t, modules, "example.test/leaf/metadata.yaml", "main: main.mcl\n")
	// The ancestor is a bare source, so mgmt searches the stage before
	// falling back to the component's own metadata path.
	putDiscoveryInput(t, modules, "example.test/leaf/main.mcl", "$enabled = true\n")
	// Use a loose open editor file: authorizing the module cache must not
	// implicitly authorize the file's parent directory on disk.
	main := workspaceTestURI(filepath.Join(t.TempDir(), "app.mcl"))
	uri := workspaceTestURI(declaration)
	const program = "import \"https://example.test/sample/component\" as component\nif $component.value {}\n"
	replies := serveReferenceSession(t,
		openReferenceDocument(main, 1, program),
		referenceQuery("definition", "definition", main, 1, 16),
		referenceQuery("import", "definition", main, 0, 15),
		referenceQuery("nested-import", "definition", uri, 0, 15),
		referenceQuery("hover", "hover", main, 1, 16),
	)
	checkReferenceLocation(t, replies["definition"], uri, referenceLocation(uri, 1, 1, 6).Range)
	checkReferenceLocation(t, replies["import"], uri, sourceRange{})
	// The module's own entry and the bare caller select different leaves.
	checkReferenceNull(t, replies["nested-import"])
	checkReferenceHover(t, replies["hover"], "bool")

	if err := os.Remove(staged); err != nil {
		t.Fatal(err)
	}
	fallback := serveReferenceSession(t,
		openReferenceDocument(main, 1, program),
		referenceQuery("nested-import", "definition", uri, 0, 15),
	)
	checkReferenceLocation(t, fallback["nested-import"], workspaceTestURI(filepath.Join(modules, module, "deps/example.test/leaf/main.mcl")), sourceRange{})
}

func TestServeStagedModuleDiagnostics(t *testing.T) {
	t.Setenv(mgmtModulePathEnv, "")
	root := t.TempDir()
	const tree = "modules/github.com/purpleidea/mgmt/modules/"
	const metadata = "main: export.mcl\n"
	current := putDiscoveryInput(t, root, tree+"first/metadata.yaml", metadata)
	putDiscoveryInput(t, root, tree+"first/export.mcl", "$enabled = true\n")
	putDiscoveryInput(t, root, ".mgmt/"+tree+"first/metadata.yaml", metadata)
	putDiscoveryInput(t, root, ".mgmt/"+tree+"first/export.mcl", "$enabled = \"legacy\"\n")

	main := workspaceTestURI(filepath.Join(root, "app.mcl"))
	send, receive := compilerDiagnosticSession(t, root)
	send(t, openReferenceDocument(main, 1, "import \"git://github.com/purpleidea/mgmt/modules/first\" as first\nif $first.enabled {}\n"))
	expectCompilerDiagnosticsClear(t, receive(t), main, "1")

	if err := os.Remove(current); err != nil {
		t.Fatal(err)
	}
	send(t, fmt.Sprintf(`{"jsonrpc":"2.0","method":"workspace/didChangeWatchedFiles","params":{"changes":[{"uri":%q,"type":3}]}}`, workspaceTestURI(current)))
	reply := receive(t)
	expectCompilerDiagnostic(t, reply, main, "1", "remote import of", "github.com/purpleidea/mgmt/modules/first")
	checkMissingRemoteModuleMarker(t, reply, "git://github.com/purpleidea/mgmt/modules/first")

	putDiscoveryInput(t, root, tree+"first/metadata.yaml", metadata)
	send(t, fmt.Sprintf(`{"jsonrpc":"2.0","method":"workspace/didChangeWatchedFiles","params":{"changes":[{"uri":%q,"type":1}]}}`, workspaceTestURI(current)))
	expectCompilerDiagnosticsClear(t, receive(t), main, "1")
}

func TestServeStagedModuleMarkerUsesConfiguredRoot(t *testing.T) {
	root, modules := t.TempDir(), filepath.Join(t.TempDir(), "not yet staged")
	t.Setenv(mgmtModulePathEnv, modules)
	const importName = "https://example.test/Mixed-Case?rev=HEAD#preview"
	const module = "example.test/Mixed-Case/"
	putDiscoveryInput(t, root, "modules/"+module+"metadata.yaml", "main: entry.mcl\n")
	putDiscoveryInput(t, root, "modules/"+module+"entry.mcl", "$enabled = true\n")
	uri := workspaceTestURI(filepath.Join(root, "app.mcl"))
	send, receive := compilerDiagnosticSession(t, root)
	send(t, openReferenceDocument(uri, 1, fmt.Sprintf("import %q as lib\nif $lib.enabled {}\n", importName)))
	reply := receive(t)
	expectCompilerDiagnostic(t, reply, uri, "1", "remote import of", importName)
	checkMissingRemoteModuleMarker(t, reply, importName)
	if _, err := os.Stat(modules); !os.IsNotExist(err) {
		t.Fatalf("diagnostics modified the configured stage: %v", err)
	}

	putDiscoveryInput(t, modules, module+"entry.mcl", "$enabled = true\n")
	metadata := putDiscoveryInput(t, modules, module+"metadata.yaml", "main: entry.mcl\n")
	send(t, fmt.Sprintf(`{"jsonrpc":"2.0","method":"workspace/didChangeWatchedFiles","params":{"changes":[{"uri":%q,"type":1}]}}`, workspaceTestURI(metadata)))
	expectCompilerDiagnosticsClear(t, receive(t), uri, "1")
}

func TestServeStagedModuleMarkerOnlyOnActualImport(t *testing.T) {
	t.Setenv(mgmtModulePathEnv, "")
	root := t.TempDir()
	const outer = "modules/example.test/outer/"
	const inner = "https://example.test/inner"
	const outerSource = "# actual importer\nimport \"" + inner + "\" as inner\n$enabled = $inner.enabled\n"
	putDiscoveryInput(t, root, outer+"metadata.yaml", "main: entry.mcl\npath: deps/\n")
	dependency := workspaceTestURI(putDiscoveryInput(t, root, outer+"entry.mcl", outerSource))
	uri := workspaceTestURI(filepath.Join(root, "app.mcl"))
	send, receive := compilerDiagnosticSession(t, root)
	send(t, openReferenceDocument(uri, 1, "import \"https://example.test/outer\" as outer\nif $outer.enabled {}\n"))
	reply := receive(t)
	d := expectCompilerDiagnostic(t, reply, uri, "1", "remote import of", inner)
	checkMissingRemoteModuleMarker(t, reply, "")
	if related := compilerDiagnosticRelatedLocation(t, d); related.URI != dependency || related.Range.Start.Line != 1 {
		t.Fatalf("expected the origin at the nested import, got %+v", related)
	}

	send(t, openReferenceDocument(dependency, 2, outerSource))
	reply = receive(t)
	d = expectCompilerDiagnostic(t, reply, dependency, "2", "remote import of", inner)
	checkMissingRemoteModuleMarker(t, reply, inner)
	if d.Range.Start.Line != 1 {
		t.Fatalf("expected the marker on the nested import, got %+v", d)
	}
}

func TestServeStagedModuleMarkerSkipsOtherFailures(t *testing.T) {
	t.Setenv(mgmtModulePathEnv, "")
	for _, tc := range []struct {
		name, metadata, source, message string
	}{
		{"missing entrypoint", "main: entry.mcl\n", "", "can't read from file"},
		{"bad metadata", "main: [\n", "", "could not parse metadata file"},
		{"parse error", "main: entry.mcl\n", "$enabled = @\n", "unrecognized"},
		{"type error", "main: entry.mcl\n", "$enabled = \"not a bool\"\n", "type error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			const module = "modules/example.test/lib/"
			putDiscoveryInput(t, root, module+"metadata.yaml", tc.metadata)
			if tc.source != "" {
				putDiscoveryInput(t, root, module+"entry.mcl", tc.source)
			}
			uri := workspaceTestURI(filepath.Join(root, "app.mcl"))
			send, receive := compilerDiagnosticSession(t, root)
			send(t, openReferenceDocument(uri, 1, "import \"https://example.test/lib\" as lib\nif $lib.enabled {}\n"))
			reply := receive(t)
			expectCompilerDiagnostic(t, reply, uri, "1", tc.message)
			checkMissingRemoteModuleMarker(t, reply, "")
		})
	}
}

func checkMissingRemoteModuleMarker(t *testing.T, reply testReply, importName string) {
	t.Helper()
	var params struct {
		Diagnostics []struct {
			Code json.RawMessage `json:"code"`
			Data json.RawMessage `json:"data"`
		} `json:"diagnostics"`
	}
	if err := json.Unmarshal(reply.Params, &params); err != nil || len(params.Diagnostics) != 1 {
		t.Fatalf("expected one wire diagnostic, got %s: %v", reply.Params, err)
	}
	d := params.Diagnostics[0]
	if importName == "" {
		if d.Code != nil || d.Data != nil {
			t.Fatalf("unexpected download marker: %s", reply.Params)
		}
		return
	}
	var data map[string]string
	if err := json.Unmarshal(d.Data, &data); err != nil || string(d.Code) != `"mcl.missingRemoteModule"` ||
		len(data) != 1 || data["import"] != importName {
		t.Fatalf("expected download marker for %q, got %s", importName, reply.Params)
	}
}

func TestServeStagedModuleDefaultsArePerWorkspace(t *testing.T) {
	t.Setenv(mgmtModulePathEnv, "")
	a, b := t.TempDir(), t.TempDir()
	const source = "import \"git://example.test/lib\" as lib\nif $lib.enabled {}\n"
	first := workspaceTestURI(putDiscoveryInput(t, a, "app.mcl", source))
	second := workspaceTestURI(putDiscoveryInput(t, b, "src/app.mcl", source))
	const module = "modules/example.test/lib/"
	putDiscoveryInput(t, a, module+"metadata.yaml", "main: main.mcl\n")
	putDiscoveryInput(t, b, module+"metadata.yaml", "main: main.mcl\n")
	aModule := workspaceTestURI(putDiscoveryInput(t, a, module+"main.mcl", "$enabled = true\n"))
	bModule := workspaceTestURI(putDiscoveryInput(t, b, module+"main.mcl", "$enabled = true\n"))
	replies := serveReferenceSessionWithParams(t,
		fmt.Sprintf(`{"workspaceFolders":[{"uri":%q},{"uri":%q}]}`, workspaceTestURI(a), workspaceTestURI(b)),
		referenceQuery("first", "definition", first, 1, 10),
		referenceQuery("second", "definition", second, 1, 10),
		referenceQuery("first-import", "definition", first, 0, 15),
		referenceQuery("second-import", "definition", second, 0, 15),
	)
	checkReferenceLocation(t, replies["first"], aModule, referenceLocation(aModule, 0, 1, 8).Range)
	checkReferenceLocation(t, replies["second"], bModule, referenceLocation(bModule, 0, 1, 8).Range)
	checkReferenceLocation(t, replies["first-import"], aModule, sourceRange{})
	checkReferenceLocation(t, replies["second-import"], bModule, sourceRange{})
}

func TestServeStagedModuleSymlinkConfinement(t *testing.T) {
	t.Setenv(mgmtModulePathEnv, "")
	root, external := t.TempDir(), t.TempDir()
	const module = "example.invalid/component/"
	putDiscoveryInput(t, external, module+"metadata.yaml", "main: export.mcl\n")
	putDiscoveryInput(t, external, module+"export.mcl", "$enabled = true\n")
	if err := os.Symlink(external, filepath.Join(root, "modules")); err != nil {
		t.Fatal(err)
	}
	main := workspaceTestURI(filepath.Join(root, "app.mcl"))
	send, receive := compilerDiagnosticSession(t, root)
	send(t, openReferenceDocument(main, 1, "import \"https://example.invalid/component\" as component\nif $component.enabled {}\n"))
	reply := receive(t)
	expectCompilerDiagnostic(t, reply, main, "1", "remote import of", "https://example.invalid/component")
	checkMissingRemoteModuleMarker(t, reply, "")
	send(t, referenceQuery("symlink-import", "definition", main, 0, 15))
	checkReferenceNull(t, receive(t))
}

func TestServeModulePathConfinement(t *testing.T) {
	base := t.TempDir()
	root, external := filepath.Join(base, "work"), filepath.Join(base, "external")
	const module = "example.test/sample/component/"
	main := workspaceTestURI(putDiscoveryInput(t, root, "app.mcl", "import \"https://example.test/sample/component\" as component\nif $component.value {}\n"))
	putDiscoveryInput(t, external, module+"metadata.yaml", "main: main.mcl\n")
	secretSource := putDiscoveryInput(t, external, module+"main.mcl", "$value = true\n")
	alias := filepath.Join(base, "alias")
	if err := os.Symlink(external, alias); err != nil {
		t.Fatal(err)
	}
	ancestor := filepath.Join(base, "ancestor")
	if err := os.Symlink(base, ancestor); err != nil {
		t.Fatal(err)
	}
	rootImport := "git://" + filepath.ToSlash(filepath.Dir(secretSource))
	rootQuery := workspaceTestURI(putDiscoveryInput(t, root, "volume.mcl", fmt.Sprintf("import %q as component\nif $component.value {}\n", rootImport)))
	linkRoot := filepath.Join(base, "link-root")
	if err := os.MkdirAll(filepath.Join(linkRoot, "example.test", "sample"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(secretSource), filepath.Join(linkRoot, module)); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, modulePath, query string }{
		{"relative traversal", "../external", main},
		{"absolute traversal", filepath.Join(base, "work") + "/../external", main},
		{"filesystem root", string(filepath.Separator), rootQuery},
		{"symlink root", alias, main},
		{"symlink ancestor", filepath.Join(ancestor, "external"), main},
		{"symlink module", linkRoot, main},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(mgmtModulePathEnv, tc.modulePath)
			replies := serveReferenceSessionWithParams(t,
				fmt.Sprintf(`{"rootUri":%q}`, workspaceTestURI(root)),
				referenceQuery("escaped", "definition", tc.query, 1, 16),
				referenceQuery("escaped-import", "definition", tc.query, 0, 12),
			)
			checkReferenceNull(t, replies["escaped"])
			checkReferenceNull(t, replies["escaped-import"])
		})
	}

	// Module-cache access does not make native local imports or a module's
	// metadata Main relative to, or able to escape into, another authority.
	escape := workspaceTestURI(putDiscoveryInput(t, root, "escape.mcl", "import \"../external/"+module+"main.mcl\" as component\nif $component.value {}\n"))
	local := workspaceTestURI(putDiscoveryInput(t, root, "local.mcl", "import \""+module+"main.mcl\" as component\nif $component.value {}\n"))
	params := fmt.Sprintf(`{"rootUri":%q}`, workspaceTestURI(root))
	t.Setenv(mgmtModulePathEnv, external)
	replies := serveReferenceSessionWithParams(t, params,
		referenceQuery("escape", "definition", escape, 1, 16),
		referenceQuery("local", "definition", local, 1, 16),
		referenceQuery("escape-import", "definition", escape, 0, 12),
		referenceQuery("local-import", "definition", local, 0, 12),
	)
	checkReferenceNull(t, replies["escape"])
	checkReferenceNull(t, replies["local"])
	checkReferenceNull(t, replies["escape-import"])
	checkReferenceNull(t, replies["local-import"])

	outer := filepath.Join(base, "outer")
	putDiscoveryInput(t, root, "private.mcl", "$value = true\n")
	putDiscoveryInput(t, outer, module+"metadata.yaml", "main: ../../../../work/private.mcl\n")
	t.Setenv(mgmtModulePathEnv, outer)
	replies = serveReferenceSessionWithParams(t, params,
		referenceQuery("metadata", "definition", main, 1, 16),
		referenceQuery("metadata-import", "definition", main, 0, 12),
	)
	checkReferenceNull(t, replies["metadata"])
	checkReferenceNull(t, replies["metadata-import"])

	t.Setenv(mgmtModulePathEnv, base)
	replies = serveReferenceSessionWithParams(t, params,
		referenceQuery("broad", "definition", escape, 1, 16),
		referenceQuery("broad-import", "definition", escape, 0, 12),
	)
	checkReferenceNull(t, replies["broad"])
	checkReferenceNull(t, replies["broad-import"])
}

func TestServeModulePathLooseOverlayIsolation(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "project")
	t.Setenv(mgmtModulePathEnv, root)
	loose := workspaceTestURI(filepath.Join(base, "app.mcl"))
	const module = "example.test/sample/component/"
	putDiscoveryInput(t, root, module+"metadata.yaml", "main: main.mcl\n")
	dependency := workspaceTestURI(putDiscoveryInput(t, root, module+"main.mcl", "$value = true\n"))
	send, receive := compilerDiagnosticSession(t, root)
	send(t, openReferenceDocument(loose, 1, "import \"project/"+module+"main.mcl\" as component\nif $component.value {}\n"))
	expectCompilerDiagnostic(t, receive(t), loose, "1", "escapes its workspace or module root")
	send(t, completionQuery("escaped-completion", loose, position{1, 14}))
	absentCompletions(t, completionTestItems(t, receive(t)), "value")
	send(t, referenceQuery("escaped-definition", "definition", loose, 1, 16))
	checkReferenceNull(t, receive(t))
	send(t, changeReferenceDocument(loose, 2, "import \"https://example.test/sample/component\" as component\nif $component.value {}\n"))
	expectCompilerDiagnosticsClear(t, receive(t), loose, "2")
	send(t, referenceQuery("configured-definition", "definition", loose, 1, 16))
	checkReferenceLocation(t, receive(t), dependency, referenceLocation(dependency, 0, 1, 6).Range)
}

func TestServeModulePathLooseMetadataIsolation(t *testing.T) {
	base := t.TempDir()
	modules := filepath.Join(base, "deps")
	workspace := filepath.Join(modules, "example.test", "lib")
	putDiscoveryInput(t, workspace, "metadata.yaml", "main: main.mcl\n")
	putDiscoveryInput(t, workspace, "main.mcl", "$value = true\n")
	metadata := workspaceTestURI(filepath.Join(base, "metadata.yaml"))
	main := workspaceTestURI(filepath.Join(base, "main.mcl"))
	for _, modulePath := range []string{"", modules} {
		t.Setenv(mgmtModulePathEnv, modulePath)
		replies := serveReferenceSessionWithParams(t,
			fmt.Sprintf(`{"rootUri":%q}`, workspaceTestURI(workspace)),
			openReferenceDocument(metadata, 1, "main: main.mcl\npath: deps/\n"),
			openReferenceDocument(main, 1, "import \"https://example.test/lib\" as component\nif $component.value {}\n"),
			completionQuery("completion", main, position{1, 14}),
		)
		items := completionTestItems(t, replies["completion"])
		if modulePath == "" {
			absentCompletions(t, items, "value")
		} else {
			needCompletionItem(t, items, "value", completionVariable)
		}
	}
}

func TestServeModulePathRenameSharedWorkspace(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	modules := filepath.Join(a, "packages")
	t.Setenv(mgmtModulePathEnv, modules)
	const module = "example.test/sample/component/"
	putDiscoveryInput(t, modules, module+"metadata.yaml", "main: main.mcl\n")
	dep := workspaceTestURI(putDiscoveryInput(t, modules, module+"main.mcl", "$value = true\n"))
	const text = "import \"https://example.test/sample/component\" as component\nif $component.value {}\n"
	first := workspaceTestURI(putDiscoveryInput(t, a, "first.mcl", text+"$private = true\n"))
	second := workspaceTestURI(putDiscoveryInput(t, b, "second.mcl", text))
	loose := workspaceTestURI(filepath.Join(t.TempDir(), "loose.mcl"))
	replies := serveReferenceSessionWithParams(t,
		fmt.Sprintf(`{"workspaceFolders":[{"uri":%q},{"uri":%q}]}`, workspaceTestURI(a), workspaceTestURI(b)),
		openReferenceDocument(loose, 1, text),
		findReferenceQuery("references", first, position{1, 16}, true),
		renameQuery("rename", first, 1, 16, "ready"),
		renameQuery("declaration", dep, 0, 3, "ready"),
		openReferenceDocument(strings.Replace(loose, "file://", "file://localhost", 1), 1, text),
		renameQuery("ambiguous-use", first, 1, 16, "ready"),
		renameQuery("ambiguous-declaration", dep, 0, 3, "ready"),
		renameQuery("independent", first, 2, 3, "local"),
	)
	checkReferenceLocations(t, replies["references"],
		referenceLocation(first, 1, 3, 19), referenceLocation(dep, 0, 1, 6),
		referenceLocation(second, 1, 3, 19), referenceLocation(loose, 1, 3, 19),
	)
	want := map[string][]textEdit{
		dep:    {renameTestEdit(0, 1, 6, "ready")},
		first:  {renameTestEdit(1, 14, 19, "ready")},
		second: {renameTestEdit(1, 14, 19, "ready")},
		loose:  {renameTestEdit(1, 14, 19, "ready")},
	}
	checkRenameChanges(t, replies["rename"], want)
	checkRenameChanges(t, replies["declaration"], want)
	checkRenameFailure(t, replies["ambiguous-use"], codeRequestFailed)
	checkRenameFailure(t, replies["ambiguous-declaration"], codeRequestFailed)
	checkRenameChanges(t, replies["independent"], map[string][]textEdit{
		first: {renameTestEdit(2, 1, 8, "local")},
	})
}

func TestServeStagedImportPathDefinitionRequiresMetadata(t *testing.T) {
	root := t.TempDir()
	t.Setenv(mgmtModulePathEnv, "")
	main := workspaceTestURI(putDiscoveryInput(t, root, "app.mcl", `import "https://example.test/absent" as absent
import "https://example.test/no-metadata" as no_metadata
`))
	putDiscoveryInput(t, root, "modules/example.test/no-metadata/main.mcl", "$value = true\n")
	replies := serveReferenceSessionWithParams(t, fmt.Sprintf(`{"rootUri":%q}`, workspaceTestURI(root)),
		referenceQuery("missing-stage", "definition", main, 0, 12),
		referenceQuery("missing-metadata", "definition", main, 1, 12),
	)
	checkReferenceNull(t, replies["missing-stage"])
	checkReferenceNull(t, replies["missing-metadata"])
}
