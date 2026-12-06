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
	"syscall"
	"testing"
)

func TestServeManagedCheckoutLinksTrackPhysicalSource(t *testing.T) {
	root, external := t.TempDir(), t.TempDir()
	t.Setenv(mgmtModulePathEnv, external)
	const remote = "https://checkout.test/team/demo"
	const relative = "checkout.test/team/demo"
	const importer = "import \"" + remote + "\" as lib\nif $lib.ready {}\n"
	main := workspaceTestURI(putDiscoveryInput(t, root, "app.mcl", importer))
	other := workspaceTestURI(filepath.Join(t.TempDir(), "other.mcl"))
	putDiscoveryInput(t, root, "git/metadata.yaml", "main: export.mcl\n")
	local := putDiscoveryInput(t, root, "git/export.mcl", "# saved checkout\n$ready = true\n")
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
	watch := func(path string, kind int) {
		t.Helper()
		send(t, fmt.Sprintf(`{"jsonrpc":"2.0","method":"workspace/didChangeWatchedFiles","params":{"changes":[{"uri":%q,"type":%d}]}}`, workspaceTestURI(path), kind))
	}
	send(t, openReferenceDocument(main, 1, importer))
	expectCompilerDiagnosticsClear(t, receive(t), main, "1")
	checkReferenceLocation(t, define("staged", main, 0, 15), stagedURI, sourceRange{})

	if err := os.Mkdir(state, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(stage, backup); err != nil {
		t.Fatal(err)
	}
	anchor := filepath.Join(state, "link")
	if err := os.Symlink(filepath.Dir(local), anchor); err != nil {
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
		"version": 1, "moduleDirectory": stage, "localDirectory": filepath.Dir(local), "repository": remote,
		"linkDevice": uint64(id.Dev), "linkInode": uint64(id.Ino),
	})
	if err != nil {
		t.Fatal(err)
	}
	putDiscoveryInput(t, state, checkoutStateFile, string(record))
	watch(marker, 1)
	checkReferenceLocation(t, define("local", main, 0, 15), localURI, sourceRange{})

	vendored := putDiscoveryInput(t, root, "with-vendor/app.mcl", importer)
	putDiscoveryInput(t, root, "with-vendor/metadata.yaml", "main: app.mcl\npath: deps/\n")
	putDiscoveryInput(t, root, "with-vendor/deps/"+relative+"/metadata.yaml", "main: exported.mcl\n")
	vendorEntry := putDiscoveryInput(t, root, "with-vendor/deps/"+relative+"/exported.mcl", "$ready = true\n")
	checkReferenceLocation(t, define("vendor", workspaceTestURI(vendored), 0, 15), workspaceTestURI(vendorEntry), sourceRange{})

	// A lookalike link to the same target must not inherit the receipt.
	if err := os.Remove(stage); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(local), stage); err != nil {
		t.Fatal(err)
	}
	watch(stage, 2)
	expectCompilerDiagnostic(t, receive(t), main, "1", "remote import of", remote)
	checkReferenceNull(t, define("unowned", main, 0, 15))
	if err := os.Remove(stage); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(anchor, stage); err != nil {
		t.Fatal(err)
	}
	watch(stage, 2)
	expectCompilerDiagnosticsClear(t, receive(t), main, "1")

	const unsaved = "# unsaved checkout\n# editor-only line\n$ready = true\n"
	send(t, openReferenceDocument(localURI, 1, unsaved))
	expectCompilerDiagnosticsClear(t, receive(t), localURI, "1")
	checkReferenceLocation(t, define("unsaved", main, 1, 9), localURI, referenceLocation(localURI, 2, 1, 6).Range)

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
