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
	"reflect"
	"strings"
	"testing"
)

func renameQuery(id, uri string, line, character int, newName string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":%q,"method":"textDocument/rename","params":{"textDocument":{"uri":%q},"position":{"line":%d,"character":%d},"newName":%q}}`, id, uri, line, character, newName)
}

func renameTestEdit(line, start, end int, name string) textEdit {
	return textEdit{Range: sourceRange{Start: position{line, start}, End: position{line, end}}, NewText: name}
}

func checkRenameFailure(t *testing.T, reply testReply, code int) {
	t.Helper()
	if reply.Error == nil || reply.Error.Code != code || len(reply.Result) != 0 {
		t.Errorf("rename %s: want RPC error %d, got %s (RPC error: %+v)", reply.ID, code, reply.Result, reply.Error)
	}
}

func checkRenameChanges(t *testing.T, reply testReply, want map[string][]textEdit) {
	t.Helper()
	var got struct {
		Changes         map[string][]textEdit `json:"changes"`
		DocumentChanges json.RawMessage       `json:"documentChanges"`
	}
	if err := json.Unmarshal(reply.Result, &got); err != nil || reply.Error != nil ||
		len(got.DocumentChanges) != 0 || !reflect.DeepEqual(got.Changes, want) {
		t.Errorf("rename %s: want changes %+v, got %s (RPC error: %+v)", reply.ID, want, reply.Result, reply.Error)
	}
}

func TestServeRenameWorkspaceEdits(t *testing.T) {
	root := t.TempDir()
	a := filepath.Join(root, "a.mcl")
	b := filepath.Join(root, "b.mcl")
	lib := filepath.Join(root, "lib.mcl")
	writeWorkspaceSource(t, a, "import \"lib.mcl\" as dep\nprint [\"😀\", $ dep . value] {}\n")
	writeWorkspaceSource(t, b, "print \"saved version does not import the library\" {}\n")
	writeWorkspaceSource(t, lib, "$value = \"disk\"\n")
	writeWorkspaceSource(t, filepath.Join(root, "unrelated.mcl"), "# import is only a comment\n$invalid =\n")
	writeWorkspaceSource(t, filepath.Join(root, "isolated.mcl"), "$value = \"different binding\"\nprint $value {}\n")
	aURI, libURI := workspaceTestURI(a), workspaceTestURI(lib)
	bURI := strings.Replace(workspaceTestURI(b), "file://", "file://localhost", 1)
	replies := serveReferenceSessionWithParams(t,
		fmt.Sprintf(`{"rootUri":%q,"capabilities":{"workspace":{"workspaceEdit":{"documentChanges":true}}}}`, workspaceTestURI(root)),
		openReferenceDocument(libURI, 7, "# overlay\n$value = \"editor\"\n"),
		changeReferenceDocument(libURI, 9, "# latest overlay\n\n$ value = \"editor\"\n"),
		changeReferenceDocument(libURI, 8, "$value = \"stale\"\n"),
		openReferenceDocument(bURI, 4, "import \"lib.mcl\" as two\nprint \"😀${two.value}\" {}\n"),
		referenceQuery("prepare", "prepareRename", aURI, 1, 23),
		referenceQuery("alias", "prepareRename", aURI, 1, 16),
		referenceQuery("surrogate", "prepareRename", aURI, 1, 9),
		renameQuery("rename", aURI, 1, 23, "replacement"),
	)
	var prepared struct {
		Range       sourceRange `json:"range"`
		Placeholder string      `json:"placeholder"`
	}
	if reply := replies["prepare"]; json.Unmarshal(reply.Result, &prepared) != nil || reply.Error != nil ||
		prepared.Placeholder != "value" || prepared.Range != renameTestEdit(1, 21, 26, "").Range {
		t.Fatalf("prepare: want only the qualified use's identifier, got %s (RPC error: %+v)", reply.Result, reply.Error)
	}
	checkReferenceNull(t, replies["alias"])
	checkReferenceNull(t, replies["surrogate"])

	type document struct {
		TextDocument struct {
			URI     string          `json:"uri"`
			Version json.RawMessage `json:"version"`
		} `json:"textDocument"`
		Edits []textEdit `json:"edits"`
	}
	var result struct {
		DocumentChanges []document      `json:"documentChanges"`
		Changes         json.RawMessage `json:"changes"`
	}
	if reply := replies["rename"]; json.Unmarshal(reply.Result, &result) != nil || reply.Error != nil ||
		len(result.Changes) != 0 || len(result.DocumentChanges) != 3 {
		t.Fatalf("rename: want exactly three versioned documents, got %s (RPC error: %+v)", reply.Result, reply.Error)
	}
	for i, want := range []struct {
		uri, version string
		edit         textEdit
	}{
		{aURI, "null", renameTestEdit(1, 21, 26, "replacement")},
		{bURI, "4", renameTestEdit(1, 15, 20, "replacement")},
		{libURI, "9", renameTestEdit(2, 2, 7, "replacement")},
	} {
		got := result.DocumentChanges[i]
		if got.TextDocument.URI != want.uri || string(got.TextDocument.Version) != want.version ||
			len(got.Edits) != 1 || got.Edits[0] != want.edit {
			t.Errorf("document %d: want %+v, got %+v (version %s)", i, want, got, got.TextDocument.Version)
		}
	}
}

func TestServeRenameAvoidsShadowedBindings(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "shadow.mcl")
	uri := workspaceTestURI(file)
	writeWorkspaceSource(t, file, `$outer = "global"
if true {
	$outer = "shadow"
	print $outer {}
}
print $outer {}
`)
	replies := serveReferenceSessionWithParams(t, fmt.Sprintf(`{"rootUri":%q}`, workspaceTestURI(root)),
		renameQuery("outer", uri, 5, 9, "global"), renameQuery("inner", uri, 3, 10, "inner"),
		renameQuery("same", uri, 0, 0, "outer"), renameQuery("invalid", uri, 0, 0, "member.path"))
	checkRenameChanges(t, replies["outer"], map[string][]textEdit{uri: {renameTestEdit(0, 1, 6, "global"), renameTestEdit(5, 7, 12, "global")}})
	checkRenameChanges(t, replies["inner"], map[string][]textEdit{uri: {renameTestEdit(2, 2, 7, "inner"), renameTestEdit(3, 8, 13, "inner")}})
	checkRenameChanges(t, replies["same"], map[string][]textEdit{})
	checkRenameFailure(t, replies["invalid"], codeInvalidParams)
}

func TestServeRenameRejectsCaptureAndDuplicateBindings(t *testing.T) {
	for _, tc := range []struct {
		name, text   string
		line, column int
	}{
		{"capture-renamed-use", "$source = \"a\"\nif true {\n\t$incoming = \"b\"\n\tprint $source {}\n}\n", 0, 1},
		{"capture-existing-use", "$incoming = \"a\"\nif true {\n\t$source = \"b\"\n\tprint $incoming {}\n}\n", 2, 2},
		{"duplicate-binding", "$source = \"a\"\n$incoming = \"b\"\n", 0, 1},
		{"duplicate-unused-parameter", "func choose($source, $incoming) { \"literal\" }\n", 0, 14},
		{"duplicate-loop-variable", "for $source, $incoming in [\"a\"] {\n\tprint \"literal\" {}\n}\n", 0, 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "main.mcl")
			writeWorkspaceSource(t, path, tc.text)
			uri := workspaceTestURI(path)
			replies := serveReferenceSessionWithParams(t, fmt.Sprintf(`{"rootUri":%q}`, workspaceTestURI(root)),
				renameQuery("collision", uri, tc.line, tc.column, "incoming"))
			reply := replies["collision"]
			checkRenameFailure(t, reply, codeRequestFailed)
			if reply.Error != nil && reply.Error.Message != errRenameCollision.Error() {
				t.Errorf("want a binding collision, got %+v", reply.Error)
			}
		})
	}
}

func TestServeRenameRejectsIncompleteBindings(t *testing.T) {
	for _, tc := range []struct{ name, main, other string }{
		{"rootless", "$value = \"a\"\n", ""},
		{"uninstantiated", "$value = \"a\"\nclass dormant {\n\tprint \"${value}\" {}\n}\n", ""},
		{"unresolved-importer", "$value = \"a\"\n", "import \"main.mcl\" as dep\nprint [$dep.value, $unresolved] {}\n"},
		{"malformed-importer", "$value = \"a\"\n", "import \"main.mcl\" as dep\nprint [$dep.value\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "main.mcl")
			writeWorkspaceSource(t, path, tc.main)
			if tc.other != "" {
				writeWorkspaceSource(t, filepath.Join(root, "other.mcl"), tc.other)
			}
			uri := workspaceTestURI(path)
			params := fmt.Sprintf(`{"rootUri":%q}`, workspaceTestURI(root))
			if tc.name == "rootless" {
				params = `{}`
			}
			replies := serveReferenceSessionWithParams(t, params, openReferenceDocument(uri, 1, tc.main),
				referenceQuery("prepare", "prepareRename", uri, 0, 2), renameQuery("rename", uri, 0, 2, "new_name"))
			checkReferenceNull(t, replies["prepare"])
			checkRenameFailure(t, replies["rename"], codeRequestFailed)
		})
	}
}

func TestServeRenameCallableBindings(t *testing.T) {
	root := t.TempDir()
	main, lib := filepath.Join(root, "main.mcl"), filepath.Join(root, "lib.mcl")
	writeWorkspaceSource(t, main, "import \"lib.mcl\" as dep\nprint dep . arrange(\"hello\") {}\ninclude dep.display as instance\n")
	writeWorkspaceSource(t, lib, "func arrange($text str) str { $text }\nclass display {\n\tprint \"class\" {}\n}\n")
	mainURI, libURI := workspaceTestURI(main), workspaceTestURI(lib)
	replies := serveReferenceSessionWithParams(t, fmt.Sprintf(`{"rootUri":%q}`, workspaceTestURI(root)),
		renameQuery("function", mainURI, 1, 14, "order"), renameQuery("class", mainURI, 2, 15, "widget"))
	checkRenameChanges(t, replies["function"], map[string][]textEdit{
		mainURI: {renameTestEdit(1, 12, 19, "order")},
		libURI:  {renameTestEdit(0, 5, 12, "order")},
	})
	checkRenameChanges(t, replies["class"], map[string][]textEdit{
		mainURI: {renameTestEdit(2, 12, 19, "widget")},
		libURI:  {renameTestEdit(1, 6, 13, "widget")},
	})
}

func TestServeRenameInMetadataProject(t *testing.T) {
	root := t.TempDir()
	main := filepath.Join(root, "main.mcl")
	metadata := filepath.Join(root, "metadata.yaml")
	pkg := filepath.Join(root, "vendor", "example.invalid", "pkg")
	export := filepath.Join(pkg, "export.mcl")
	if err := os.MkdirAll(pkg, 0755); err != nil {
		t.Fatal(err)
	}
	writeWorkspaceSource(t, main, "import \"git://example.invalid/pkg\" as pkg\nprint [$pkg.value] {}\n")
	writeWorkspaceSource(t, metadata, "main: main.mcl\npath: absent/\n")
	writeWorkspaceSource(t, filepath.Join(pkg, "metadata.yaml"), "main: export.mcl\n")
	writeWorkspaceSource(t, export, "$value = \"dependency\"\n")
	mainURI, exportURI := workspaceTestURI(main), workspaceTestURI(export)
	replies := serveReferenceSessionWithParams(t, fmt.Sprintf(`{"rootUri":%q}`, workspaceTestURI(root)),
		openReferenceDocument(workspaceTestURI(metadata), 1, "main: main.mcl\npath: vendor/\n"),
		renameQuery("rename", mainURI, 1, 13, "changed"))
	checkRenameChanges(t, replies["rename"], map[string][]textEdit{
		mainURI:   {renameTestEdit(1, 12, 17, "changed")},
		exportURI: {renameTestEdit(0, 1, 6, "changed")},
	})
}

func TestServeRenameRejectsAmbiguousOverlays(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "main.mcl")
	const text = "$value = \"saved\"\nprint $value {}\n"
	writeWorkspaceSource(t, path, text)
	uri := workspaceTestURI(path)
	alias := strings.Replace(uri, "file://", "file://localhost", 1)
	replies := serveReferenceSessionWithParams(t, fmt.Sprintf(`{"rootUri":%q}`, workspaceTestURI(root)),
		openReferenceDocument(uri, 1, text),
		openReferenceDocument(alias, 2, "$value = \"different buffer\"\n"),
		referenceQuery("prepare", "prepareRename", uri, 0, 2),
		renameQuery("rename", uri, 0, 2, "replacement"),
	)
	checkReferenceNull(t, replies["prepare"])
	checkRenameFailure(t, replies["rename"], codeRequestFailed)
}
