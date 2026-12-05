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
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestServeModuleRootsLiveConfiguration(t *testing.T) {
	t.Setenv(moduleRootsEnv, "")
	root, external := t.TempDir(), t.TempDir()
	main := workspaceTestURI(filepath.Join(root, "app.mcl"))
	inside := putDiscoveryInput(t, root, "packages/sample/component/main.mcl", "$value = true\n$inside = true\n")
	outside := putDiscoveryInput(t, external, "sample/component/main.mcl", "$value = true\n$disk = true\n")
	insideURI, outsideURI := workspaceTestURI(inside), workspaceTestURI(outside)
	send, receive := serveWorkspaceTrace(t)
	send(t, fmt.Sprintf(`{"jsonrpc":"2.0","id":"init","method":"initialize","params":{"rootUri":%q,"initializationOptions":{"moduleRoots":["packages",%q]}}}`, workspaceTestURI(root), external))
	if reply := receive(t); reply.Error != nil || string(reply.ID) != `"init"` {
		t.Fatalf("initialize: %+v", reply)
	}
	send(t, openReferenceDocument(main, 1, "import \"sample/component\" as component\nif $component.value {}\n"))
	expectCompilerDiagnosticsClear(t, receive(t), main, "1")
	send(t, openReferenceDocument(outsideURI, 2, "# overlay\n$value = \"wrong type\"\n$overlay = true\n"))
	expectCompilerDiagnosticsClear(t, receive(t), outsideURI, "2")
	send(t, referenceQuery("first", "definition", main, 1, 16))
	checkReferenceLocation(t, receive(t), insideURI, referenceLocation(insideURI, 0, 1, 6).Range)
	send(t, completionQuery("first-completion", main, position{1, 14}))
	items := completionTestItems(t, receive(t))
	needCompletionItem(t, items, "inside", completionVariable)
	absentCompletions(t, items, "disk", "overlay")

	send(t, fmt.Sprintf(`{"jsonrpc":"2.0","method":"workspace/didChangeConfiguration","params":{"settings":{"mcl":{"moduleRoots":[%q]}}}}`, external))
	expectCompilerDiagnostic(t, receive(t), main, "1", "type error", "bool", "str")
	send(t, referenceQuery("external", "definition", main, 1, 16))
	checkReferenceLocation(t, receive(t), outsideURI, referenceLocation(outsideURI, 1, 1, 6).Range)
	send(t, completionQuery("external-completion", main, position{1, 14}))
	items = completionTestItems(t, receive(t))
	needCompletionItem(t, items, "overlay", completionVariable)
	absentCompletions(t, items, "inside", "disk")
	send(t, renameQuery("external-rename", main, 1, 16, "ready"))
	checkRenameChanges(t, receive(t), map[string][]textEdit{
		main:       {renameTestEdit(1, 14, 19, "ready")},
		outsideURI: {renameTestEdit(1, 1, 6, "ready")},
	})

	send(t, `{"jsonrpc":"2.0","method":"workspace/didChangeConfiguration","params":{"settings":{"moduleRoots":[]}}}`)
	expectCompilerDiagnostic(t, receive(t), main, "1", "system import of", "sample/component")
	send(t, referenceQuery("removed", "definition", main, 1, 16))
	checkReferenceNull(t, receive(t))
	send(t, completionQuery("removed-completion", main, position{1, 14}))
	absentCompletions(t, completionTestItems(t, receive(t)), "inside", "overlay", "disk", "value")
	send(t, renameQuery("removed-rename", main, 1, 16, "ready"))
	checkRenameFailure(t, receive(t), codeRequestFailed)
}

func TestServeModuleRootsEnvironmentAndMetadata(t *testing.T) {
	missing, modules := t.TempDir(), t.TempDir()
	t.Setenv(moduleRootsEnv, missing+string(os.PathListSeparator)+modules)
	module := "example.test/sample/component/"
	putDiscoveryInput(t, modules, module+"metadata.yaml", "main: src/custom.mcl\npath: deps/\n")
	declaration := putDiscoveryInput(t, modules, module+"src/custom.mcl", "import \"https://example.test/leaf\" as leaf\n$value = $leaf.enabled\n")
	putDiscoveryInput(t, modules, module+"deps/example.test/leaf/metadata.yaml", "main: main.mcl\n")
	putDiscoveryInput(t, modules, module+"deps/example.test/leaf/main.mcl", "$enabled = true\n")
	putDiscoveryInput(t, modules, "example.test/leaf/metadata.yaml", "main: main.mcl\n")
	putDiscoveryInput(t, modules, "example.test/leaf/main.mcl", "$enabled = \"lower priority\"\n")
	// Use a loose open editor file: authorizing the module cache must not
	// implicitly authorize the file's parent directory on disk.
	main := workspaceTestURI(filepath.Join(t.TempDir(), "app.mcl"))
	uri := workspaceTestURI(declaration)
	replies := serveReferenceSession(t,
		openReferenceDocument(main, 1, "import \"https://example.test/sample/component\" as component\nif $component.value {}\n"),
		referenceQuery("definition", "definition", main, 1, 16),
		referenceQuery("hover", "hover", main, 1, 16),
	)
	checkReferenceLocation(t, replies["definition"], uri, referenceLocation(uri, 1, 1, 6).Range)
	checkReferenceHover(t, replies["hover"], "bool")
}

func TestServeModuleRootsConfinement(t *testing.T) {
	t.Setenv(moduleRootsEnv, "")
	base := t.TempDir()
	root, external := filepath.Join(base, "work"), filepath.Join(base, "external")
	main := workspaceTestURI(putDiscoveryInput(t, root, "app.mcl", "import \"sample/component/\" as component\nif $component.value {}\n"))
	secretSource := putDiscoveryInput(t, external, "sample/component/main.mcl", "$value = true\n")
	alias := filepath.Join(base, "alias")
	if err := os.Symlink(external, alias); err != nil {
		t.Fatal(err)
	}
	ancestor := filepath.Join(base, "ancestor")
	if err := os.Symlink(base, ancestor); err != nil {
		t.Fatal(err)
	}
	rootImport := strings.TrimPrefix(filepath.ToSlash(filepath.Dir(secretSource)), "/") + "/"
	rootQuery := workspaceTestURI(putDiscoveryInput(t, root, "volume.mcl", fmt.Sprintf("import %q as component\nif $component.value {}\n", rootImport)))
	linkRoot := filepath.Join(base, "link-root")
	if err := os.MkdirAll(filepath.Join(linkRoot, "sample"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(secretSource), filepath.Join(linkRoot, "sample/component")); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, moduleRoot, query string }{
		{"relative traversal", "../external", main},
		{"filesystem root", string(filepath.Separator), rootQuery},
		{"symlink root", alias, main},
		{"symlink ancestor", filepath.Join(ancestor, "external"), main},
		{"symlink module", linkRoot, main},
	} {
		t.Run(tc.name, func(t *testing.T) {
			replies := serveReferenceSessionWithParams(t,
				fmt.Sprintf(`{"rootUri":%q,"initializationOptions":{"moduleRoots":[%q]}}`, workspaceTestURI(root), tc.moduleRoot),
				referenceQuery("escaped", "definition", tc.query, 1, 16),
			)
			checkReferenceNull(t, replies["escaped"])
		})
	}

	// Being authorized for module lookup is not permission for an ordinary
	// local import or metadata Main to cross between the authorities.
	outer := filepath.Join(base, "outer")
	local := workspaceTestURI(putDiscoveryInput(t, root, "local.mcl", "import \"../external/sample/component/main.mcl\" as component\nif $component.value {}\n"))
	putDiscoveryInput(t, outer, "sample/component/metadata.yaml", "main: ../../../external/sample/component/main.mcl\n")
	replies := serveReferenceSessionWithParams(t,
		fmt.Sprintf(`{"rootUri":%q,"initializationOptions":{"moduleRoots":[%q,%q]}}`, workspaceTestURI(root), outer, external),
		referenceQuery("local", "definition", local, 1, 16),
		referenceQuery("metadata", "definition", main, 1, 16),
	)
	checkReferenceNull(t, replies["local"])
	checkReferenceNull(t, replies["metadata"])
	broad := serveReferenceSessionWithParams(t,
		fmt.Sprintf(`{"rootUri":%q,"initializationOptions":{"moduleRoots":[%q]}}`, workspaceTestURI(root), base),
		referenceQuery("broad", "definition", local, 1, 16),
	)
	checkReferenceNull(t, broad["broad"])
}

func TestServeModuleRootsLooseOverlayIsolation(t *testing.T) {
	t.Setenv(moduleRootsEnv, "")
	base := t.TempDir()
	root := filepath.Join(base, "project")
	loose := workspaceTestURI(filepath.Join(base, "app.mcl"))
	dependency := workspaceTestURI(putDiscoveryInput(t, root, "private.mcl", "$value = true\n"))
	send, receive := compilerDiagnosticSession(t, root)
	send(t, openReferenceDocument(loose, 1, "import \"project/private.mcl\" as component\nif $component.value {}\n"))
	expectCompilerDiagnostic(t, receive(t), loose, "1", "escapes its workspace or module root")
	send(t, completionQuery("escaped-completion", loose, position{1, 14}))
	absentCompletions(t, completionTestItems(t, receive(t)), "value")
	send(t, fmt.Sprintf(`{"jsonrpc":"2.0","method":"workspace/didChangeConfiguration","params":{"settings":{"moduleRoots":[%q]}}}`, root))
	send(t, referenceQuery("escaped-definition", "definition", loose, 1, 16))
	checkReferenceNull(t, receive(t))
	send(t, changeReferenceDocument(loose, 2, "import \"private.mcl\" as component\nif $component.value {}\n"))
	expectCompilerDiagnosticsClear(t, receive(t), loose, "2")
	send(t, referenceQuery("configured-definition", "definition", loose, 1, 16))
	checkReferenceLocation(t, receive(t), dependency, referenceLocation(dependency, 0, 1, 6).Range)
}

func TestServeModuleRootsLooseMetadataIsolation(t *testing.T) {
	t.Setenv(moduleRootsEnv, "")
	base := t.TempDir()
	modules := filepath.Join(base, "deps")
	workspace := filepath.Join(modules, "example.test", "lib")
	putDiscoveryInput(t, workspace, "metadata.yaml", "main: main.mcl\n")
	putDiscoveryInput(t, workspace, "main.mcl", "$value = true\n")
	metadata := workspaceTestURI(filepath.Join(base, "metadata.yaml"))
	main := workspaceTestURI(filepath.Join(base, "main.mcl"))
	replies := serveReferenceSessionWithParams(t,
		fmt.Sprintf(`{"rootUri":%q}`, workspaceTestURI(workspace)),
		openReferenceDocument(metadata, 1, "main: main.mcl\npath: deps/\n"),
		openReferenceDocument(main, 1, "import \"https://example.test/lib\" as component\nif $component.value {}\n"),
		completionQuery("escaped", main, position{1, 14}),
		fmt.Sprintf(`{"jsonrpc":"2.0","method":"workspace/didChangeConfiguration","params":{"settings":{"moduleRoots":[%q]}}}`, modules),
		completionQuery("configured", main, position{1, 14}),
	)
	absentCompletions(t, completionTestItems(t, replies["escaped"]), "value")
	needCompletionItem(t, completionTestItems(t, replies["configured"]), "value", completionVariable)
}

func TestServeModuleRootsRenameSharedWorkspace(t *testing.T) {
	t.Setenv(moduleRootsEnv, "")
	a, b := t.TempDir(), t.TempDir()
	modules := filepath.Join(a, "packages")
	dep := workspaceTestURI(putDiscoveryInput(t, modules, "sample/component/main.mcl", "$value = true\n"))
	const text = "import \"sample/component\" as component\nif $component.value {}\n"
	first := workspaceTestURI(putDiscoveryInput(t, a, "first.mcl", text+"$private = true\n"))
	second := workspaceTestURI(putDiscoveryInput(t, b, "second.mcl", text))
	loose := workspaceTestURI(filepath.Join(t.TempDir(), "loose.mcl"))
	replies := serveReferenceSessionWithParams(t,
		fmt.Sprintf(`{"workspaceFolders":[{"uri":%q},{"uri":%q}],"initializationOptions":{"moduleRoots":[%q]}}`, workspaceTestURI(a), workspaceTestURI(b), modules),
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
