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
	"testing"
)

func TestServeFormattingOverlay(t *testing.T) {
	filename := filepath.Join(t.TempDir(), "main.mcl")
	const disk = "$disk=1\n"
	writeWorkspaceSource(t, filename, disk)
	uri := workspaceTestURI(filename)

	const source = "# keep this comment\n$overlay=\"é😀\""
	const formatted = "# keep this comment\n$overlay = \"é😀\"\n"
	replies := serveReferenceSession(t,
		openReferenceDocument(uri, 1, disk),
		changeReferenceDocument(uri, 2, source),
		formattingQuery("without-newline", uri),
		formattingQuery("before-client-change", uri),
		changeReferenceDocument(uri, 3, source+"\n"),
		formattingQuery("with-newline", uri),
		changeReferenceDocument(uri, 4, formatted),
		formattingQuery("already-formatted", uri),
		changeReferenceDocument(uri, 5, "$overlay = ["),
		formattingQuery("invalid-source", uri),
		fmt.Sprintf(`{"jsonrpc":"2.0","method":"textDocument/didClose","params":{"textDocument":{"uri":%q}}}`, uri),
		formattingQuery("closed", uri),
	)
	for _, tc := range []struct {
		id  string
		end position
	}{
		{"without-newline", position{Line: 1, Character: 14}}, // é uses one UTF-16 unit, 😀 uses two.
		{"before-client-change", position{Line: 1, Character: 14}},
		{"with-newline", position{Line: 2}},
	} {
		reply := replies[tc.id]
		var edits []textEdit
		want := textEdit{Range: sourceRange{End: tc.end}, NewText: formatted}
		if err := json.Unmarshal(reply.Result, &edits); reply.Error != nil || err != nil || len(edits) != 1 || edits[0] != want {
			t.Errorf("format %s: want %+v, got %s (RPC error: %+v)", tc.id, want, reply.Result, reply.Error)
		}
	}
	for _, id := range []string{"already-formatted", "invalid-source", "closed"} {
		if reply := replies[id]; reply.Error != nil || string(reply.Result) != "[]" {
			t.Errorf("format %s: want no edits, got %s (RPC error: %+v)", id, reply.Result, reply.Error)
		}
	}
	if got, err := os.ReadFile(filename); err != nil || string(got) != disk {
		t.Errorf("format changed the file on disk: got %q, err %v", got, err)
	}
}

func formattingQuery(id, uri string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":%q,"method":"textDocument/formatting","params":{"textDocument":{"uri":%q},"options":{"tabSize":4,"insertSpaces":true}}}`, id, uri)
}
