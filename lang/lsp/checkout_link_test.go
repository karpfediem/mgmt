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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestServeManagedCheckoutLinksTrackPhysicalSource(t *testing.T) {
	root, external, localParent := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv(mgmtModulePathEnv, external)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	const remote = "https://checkout.test/team/demo"
	const relative = "checkout.test/team/demo"
	const importer = "import \"" + remote + "\" as lib\nif $lib.ready {}\n"
	main := workspaceTestURI(putDiscoveryInput(t, root, "app.mcl", importer))
	other := workspaceTestURI(filepath.Join(t.TempDir(), "other.mcl"))
	const localText = "# saved checkout\nimport \"../helper.mcl\" as helper\n$ready = $helper.ready\n"
	selected := filepath.Join(localParent, "selected-folder")
	putDiscoveryInput(t, selected, "metadata.yaml", "main: code/export.mcl\n")
	putDiscoveryInput(t, selected, "helper.mcl", "$ready = true\n")
	local := putDiscoveryInput(t, selected, "code/export.mcl", localText)
	localURI := workspaceTestURI(local)
	stage := filepath.Join(external, relative)
	putDiscoveryInput(t, stage, "metadata.yaml", "main: saved.mcl\n")
	stagedURI := workspaceTestURI(putDiscoveryInput(t, stage, "saved.mcl", "$ready = true\n"))
	state := checkoutStateDirectory(stage)
	marker := filepath.Join(state, checkoutStateFile)
	backup := filepath.Join(state, "staged")

	send, receive := compilerDiagnosticSession(t, root)
	define := func(query, uri string, line, col int) testReply {
		t.Helper()
		send(t, referenceQuery(query, "definition", uri, line, col))
		return receive(t)
	}
	hoverImport := func(query, uri string) testReply {
		t.Helper()
		send(t, referenceQuery(query, "hover", uri, 0, 15))
		return receive(t)
	}
	watch := func(path string, kind int) {
		t.Helper()
		send(t, fmt.Sprintf(`{"jsonrpc":"2.0","method":"workspace/didChangeWatchedFiles","params":{"changes":[{"uri":%q,"type":%d}]}}`, workspaceTestURI(path), kind))
	}
	send(t, openReferenceDocument(main, 1, importer))
	expectCompilerDiagnosticsClear(t, receive(t), main, "1")
	checkReferenceLocation(t, define("staged", main, 0, 15), stagedURI, sourceRange{})
	checkDocumentationHover(t, importer, hoverImport("staged-card", main), "markdown", remote, "Kind:** Module", "`ready` (`variable`)", filepath.Join(stage, "saved.mcl"))

	if err := os.Mkdir(state, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(stage, backup); err != nil {
		t.Fatal(err)
	}
	anchor := filepath.Join(state, "link")
	if err := os.Symlink(selected, anchor); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(anchor, stage); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(stage)
	if err != nil {
		t.Fatal(err)
	}
	id := info.Sys().(*syscall.Stat_t)
	record, err := json.Marshal(map[string]any{
		"version": 2, "moduleDirectory": stage, "targetDirectory": selected, "workspace": root, "role": "local",
		"linkDevice": uint64(id.Dev), "linkInode": uint64(id.Ino),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, record, 0o600); err != nil {
		t.Fatal(err)
	}
	watch(marker, 1)
	expectCompilerDiagnostic(t, receive(t), main, "1", "remote import of", remote)
	checkReferenceNull(t, define("unapproved", main, 0, 15))
	checkReferenceNull(t, hoverImport("unapproved-card", main))
	config, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	private := filepath.Join(config, checkoutApprovalDirectory)
	if err := os.MkdirAll(private, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(private, checkoutApprovalKey(root, stage, selected, info)), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	watch(marker, 2)
	expectCompilerDiagnosticsClear(t, receive(t), main, "1")
	checkReferenceLocation(t, define("local", main, 0, 15), localURI, sourceRange{})
	checkDocumentationHover(t, importer, hoverImport("local-card", main), "markdown", remote, "saved checkout", local)

	vendored := putDiscoveryInput(t, root, "with-vendor/app.mcl", importer)
	putDiscoveryInput(t, root, "with-vendor/metadata.yaml", "main: app.mcl\npath: deps/\n")
	putDiscoveryInput(t, root, "with-vendor/deps/"+relative+"/metadata.yaml", "main: exported.mcl\n")
	vendorEntry := putDiscoveryInput(t, root, "with-vendor/deps/"+relative+"/exported.mcl", "$ready = true\n")
	checkReferenceLocation(t, define("vendor", workspaceTestURI(vendored), 0, 15), workspaceTestURI(vendorEntry), sourceRange{})
	checkDocumentationHover(t, importer, hoverImport("vendor-card", workspaceTestURI(vendored)), "markdown", remote, vendorEntry)

	// A lookalike link to the same target must not inherit the receipt.
	if err := os.Remove(stage); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(selected, stage); err != nil {
		t.Fatal(err)
	}
	watch(stage, 2)
	expectCompilerDiagnostic(t, receive(t), main, "1", "remote import of", remote)
	checkReferenceNull(t, define("unowned", main, 0, 15))
	checkReferenceNull(t, hoverImport("unowned-card", main))
	if err := os.Remove(stage); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(anchor, stage); err != nil {
		t.Fatal(err)
	}
	watch(stage, 2)
	expectCompilerDiagnosticsClear(t, receive(t), main, "1")

	// A genuine second workspace using the same stage is not authorized by
	// the first workspace's selection (nor by the workspace's own receipt).
	secondRoot := t.TempDir()
	second := workspaceTestURI(putDiscoveryInput(t, secondRoot, "app.mcl", importer))
	secondSend, secondReceive := compilerDiagnosticSession(t, secondRoot)
	secondSend(t, openReferenceDocument(second, 1, importer))
	expectCompilerDiagnostic(t, secondReceive(t), second, "1", "remote import of", remote)
	secondSend(t, referenceQuery("second-workspace", "definition", second, 0, 15))
	checkReferenceNull(t, secondReceive(t))

	putDiscoveryInput(t, localParent, "outside.mcl", "$ready = true\n")
	putDiscoveryInput(t, selected, "code/export.mcl", "import \"../../outside.mcl\" as outside\n$ready = $outside.ready\n")
	watch(local, 2)
	expectCompilerDiagnostic(t, receive(t), main, "1", "escapes its workspace or module root")
	putDiscoveryInput(t, selected, "code/export.mcl", localText)
	watch(local, 2)
	expectCompilerDiagnosticsClear(t, receive(t), main, "1")

	const unsaved = "# unsaved checkout\n# editor-only line\n$ready = true\n"
	send(t, openReferenceDocument(localURI, 1, unsaved))
	expectCompilerDiagnosticsClear(t, receive(t), localURI, "1")
	checkReferenceLocation(t, define("unsaved", main, 1, 9), localURI, referenceLocation(localURI, 2, 1, 6).Range)
	checkDocumentationHover(t, importer, hoverImport("unsaved-card", main), "markdown", remote, "unsaved checkout\neditor-only line", local)

	send(t, openReferenceDocument(other, 1, importer))
	d := expectCompilerDiagnostic(t, receive(t), other, "1", "remote import of", remote)
	if len(d.RelatedInformation) != 0 {
		t.Fatalf("unrelated source was given checkout locations: %+v", d)
	}
	checkReferenceNull(t, define("denied", other, 0, 15))
	send(t, fmt.Sprintf(`{"jsonrpc":"2.0","method":"textDocument/didClose","params":{"textDocument":{"uri":%q}}}`, other))
	expectCompilerDiagnosticsClear(t, receive(t), other, "")

	send(t, changeReferenceDocument(localURI, 2, "# unsaved error\n$ready = @\n"))
	expectCompilerDiagnostic(t, receive(t), localURI, "2", "unrecognized")
	d = expectCompilerDiagnostic(t, receive(t), main, "1", "unrecognized")
	if related := compilerDiagnosticRelatedLocation(t, d); related.URI != localURI || related.Range.Start.Line != 1 {
		t.Fatalf("expected the canonical checkout diagnostic at %s: %+v", localURI, related)
	}

	if err := os.Remove(stage); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(backup, stage); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	watch(marker, 3)
	expectCompilerDiagnosticsClear(t, receive(t), main, "1")
	checkReferenceLocation(t, define("restored", main, 0, 15), stagedURI, sourceRange{})
}

func TestServeManagedDownloadedCheckoutTracksCanonicalCache(t *testing.T) {
	root, modules := t.TempDir(), t.TempDir()
	t.Setenv(mgmtModulePathEnv, modules)
	const repository = "https://github.com/checkout/demo"
	const remote = repository + "/packages/nested"
	const relative = "github.com/checkout/demo/packages/nested"
	const importer = "import \"" + remote + "\" as lib\nif $lib.ready {}\n"
	const leaf = "https://checkout.test/team/leaf"
	const sourceText = "import \"../../shared.mcl\" as shared\nimport \"" + leaf + "\" as local\n$ready = $shared.ready\n"
	stage := filepath.Join(modules, relative)
	digest := sha256.Sum256([]byte(repository + "\x00" + relative))
	cache := filepath.Join(modules, ".mgmt", "downloads", hex.EncodeToString(digest[:]))
	target := filepath.Join(cache, "packages", "nested")
	main := workspaceTestURI(putDiscoveryInput(t, root, "app.mcl", importer))
	putDiscoveryInput(t, target, "metadata.yaml", "main: export.mcl\n")
	entry := putDiscoveryInput(t, target, "export.mcl", sourceText)
	shared := putDiscoveryInput(t, cache, "shared.mcl", "$ready = true\n")
	publishTestCheckoutLink(t, stage, target, map[string]any{
		"version": 2, "targetDirectory": target, "role": "downloaded", "repository": repository,
	})
	local := filepath.Join(root, "chosen-folder")
	putDiscoveryInput(t, local, "metadata.yaml", "main: result.mcl\n")
	putDiscoveryInput(t, local, "result.mcl", "$ready = true\n")
	publishTestCheckoutLink(t, filepath.Join(modules, "checkout.test/team/leaf"), local, map[string]any{
		"version": 2, "targetDirectory": local, "role": "local", "workspace": root,
	})

	send, receive := compilerDiagnosticSession(t, root)
	watch := func(path string) {
		t.Helper()
		send(t, fmt.Sprintf(`{"jsonrpc":"2.0","method":"workspace/didChangeWatchedFiles","params":{"changes":[{"uri":%q,"type":2}]}}`, workspaceTestURI(path)))
	}
	send(t, openReferenceDocument(main, 1, importer))
	expectCompilerDiagnosticsClear(t, receive(t), main, "1")
	send(t, referenceQuery("cached", "definition", main, 0, 15))
	checkReferenceLocation(t, receive(t), workspaceTestURI(entry), sourceRange{})

	// A shared download resolves local dependencies under the importing
	// program's workspace, not whichever workspace read its cache first.
	secondRoot := t.TempDir()
	second := workspaceTestURI(putDiscoveryInput(t, secondRoot, "app.mcl", importer))
	secondSend, secondReceive := compilerDiagnosticSession(t, secondRoot)
	secondSend(t, openReferenceDocument(second, 1, importer))
	expectCompilerDiagnostic(t, secondReceive(t), second, "1", "remote import of", leaf)

	// A refresh substitutes new bytes at the same canonical source path.
	refresh := putDiscoveryInput(t, modules, "fresh.mcl", "$ready = @\n")
	if err := os.Rename(refresh, shared); err != nil {
		t.Fatal(err)
	}
	watch(shared)
	d := expectCompilerDiagnostic(t, receive(t), main, "1", "unrecognized")
	if related := compilerDiagnosticRelatedLocation(t, d); related.URI != workspaceTestURI(shared) {
		t.Fatalf("refreshed source diagnostic did not use the canonical cache URI: %+v", related)
	}

	putDiscoveryInput(t, filepath.Dir(cache), "outside.mcl", "$ready = true\n")
	putDiscoveryInput(t, target, "export.mcl", "import \"../../../outside.mcl\" as outside\n$ready = $outside.ready\n")
	watch(entry)
	expectCompilerDiagnostic(t, receive(t), main, "1", "escapes its workspace or module root")
}

func TestServeManagedLegacyCheckoutStillResolves(t *testing.T) {
	root, modules := t.TempDir(), t.TempDir()
	t.Setenv(mgmtModulePathEnv, modules)
	const remote = "https://checkout.test/team/legacy"
	const importer = "import \"" + remote + "\" as lib\nif $lib.ready {}\n"
	stage := filepath.Join(modules, "checkout.test/team/legacy")
	target := filepath.Join(root, "legacy-source")
	putDiscoveryInput(t, target, "metadata.yaml", "main: result.mcl\n")
	entry := putDiscoveryInput(t, target, "result.mcl", "$ready = true\n")
	publishTestCheckoutLink(t, stage, target, map[string]any{
		"version": 1, "localDirectory": target, "worktree": target, "repository": remote, "namespace": "checkout.test/team/legacy",
	})
	main := workspaceTestURI(putDiscoveryInput(t, root, "app.mcl", importer))
	send, receive := compilerDiagnosticSession(t, root)
	send(t, openReferenceDocument(main, 1, importer))
	expectCompilerDiagnosticsClear(t, receive(t), main, "1")
	send(t, referenceQuery("legacy", "definition", main, 0, 15))
	checkReferenceLocation(t, receive(t), workspaceTestURI(entry), sourceRange{})
}

func publishTestCheckoutLink(t *testing.T, stage, target string, fields map[string]any) {
	t.Helper()
	state := checkoutStateDirectory(stage)
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	anchor := filepath.Join(state, "link")
	if err := os.Symlink(target, anchor); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(anchor, stage); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(stage)
	if err != nil {
		t.Fatal(err)
	}
	id := info.Sys().(*syscall.Stat_t)
	fields["moduleDirectory"], fields["linkDevice"], fields["linkInode"] = stage, uint64(id.Dev), uint64(id.Ino)
	record, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, checkoutStateFile), record, 0o600); err != nil {
		t.Fatal(err)
	}
}
