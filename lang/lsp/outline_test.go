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
// additional permission.

package lsp

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func documentSymbolQuery(id, uri string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":%q,"method":"textDocument/documentSymbol","params":{"textDocument":{"uri":%q}}}`, id, uri)
}

func outlineRange(line, col, endLine, endCol int) sourceRange {
	return sourceRange{Start: position{Line: line, Character: col}, End: position{Line: endLine, Character: endCol}}
}

func TestServeDocumentSymbolHierarchy(t *testing.T) {
	const uri = "untitled:outline"
	const source = `$x int = 1
class outer : local {
  $x str = "😀" # trailing comment
  func greet($x str) str {
    $x
  }
  if "😀" == "😀" { widget : item "two" {}
    $ x = "😀"
  }
  class inner {
    $x = [
      "😀",
    ]
  }
}
collect series:item "later" {}
panic("not a resource")
# class ghost {}
$last = if true { "😀" } else { "right" }`
	const params = `{"capabilities":{"textDocument":{"documentSymbol":{"hierarchicalDocumentSymbolSupport":true}}}}`
	replies := serveReferenceSessionWithParams(t, params, openReferenceDocument(uri, 1, source), documentSymbolQuery("hierarchy", uri))
	var init struct {
		Capabilities struct {
			DocumentSymbolProvider bool `json:"documentSymbolProvider"`
		} `json:"capabilities"`
	}
	if err := json.Unmarshal(replies["init"].Result, &init); err != nil || !init.Capabilities.DocumentSymbolProvider {
		t.Fatalf("initialize did not advertise document symbols: %s (%v)", replies["init"].Result, err)
	}
	want := []documentSymbol{
		{Name: "x", Kind: 13, Range: outlineRange(0, 0, 0, 10), SelectionRange: outlineRange(0, 1, 0, 2)},
		{Name: "outer:local", Kind: 5, Range: outlineRange(1, 0, 14, 1), SelectionRange: outlineRange(1, 6, 1, 19), Children: []documentSymbol{
			{Name: "x", Kind: 13, Range: outlineRange(2, 2, 2, 15), SelectionRange: outlineRange(2, 3, 2, 4)},
			{Name: "greet", Kind: 12, Range: outlineRange(3, 2, 5, 3), SelectionRange: outlineRange(3, 7, 3, 12)},
			{Name: "widget:item", Kind: 19, Range: outlineRange(6, 20, 6, 42), SelectionRange: outlineRange(6, 20, 6, 33)},
			{Name: "x", Kind: 13, Range: outlineRange(7, 4, 7, 14), SelectionRange: outlineRange(7, 6, 7, 7)},
			{Name: "inner", Kind: 5, Range: outlineRange(9, 2, 13, 3), SelectionRange: outlineRange(9, 8, 9, 13), Children: []documentSymbol{
				{Name: "x", Kind: 13, Range: outlineRange(10, 4, 12, 5), SelectionRange: outlineRange(10, 5, 10, 6)},
			}},
		}},
		{Name: "series:item", Kind: 19, Range: outlineRange(15, 0, 15, 30), SelectionRange: outlineRange(15, 8, 15, 19)},
		{Name: "last", Kind: 13, Range: outlineRange(18, 0, 18, 41), SelectionRange: outlineRange(18, 1, 18, 5)},
	}
	checkDocumentSymbols(t, replies["hierarchy"], want)
}

func TestServeDocumentSymbolRecovery(t *testing.T) {
	const uri = "untitled:outline-recovery"
	const source = `$before = true
class kept {
  $broken = )
  $after str = "😀"
}
$tail = false
class unfinished {
  $notlifted = 1
`
	const params = `{"capabilities":{"textDocument":{"documentSymbol":{"hierarchicalDocumentSymbolSupport":true}}}}`
	replies := serveReferenceSessionWithParams(t, params, openReferenceDocument(uri, 1, source), documentSymbolQuery("recovered", uri))
	checkDocumentSymbols(t, replies["recovered"], []documentSymbol{
		{Name: "before", Kind: 13, Range: outlineRange(0, 0, 0, 14), SelectionRange: outlineRange(0, 1, 0, 7)},
		{Name: "kept", Kind: 5, Range: outlineRange(1, 0, 4, 1), SelectionRange: outlineRange(1, 6, 1, 10), Children: []documentSymbol{
			{Name: "after", Kind: 13, Range: outlineRange(3, 2, 3, 19), SelectionRange: outlineRange(3, 3, 3, 8)},
		}},
		{Name: "tail", Kind: 13, Range: outlineRange(5, 0, 5, 13), SelectionRange: outlineRange(5, 1, 5, 5)},
	})
}

func TestServeDocumentSymbolFlatAndSavedSources(t *testing.T) {
	root := t.TempDir()
	filename := filepath.Join(root, "main.mcl")
	external := filepath.Join(t.TempDir(), "external.mcl")
	link := filepath.Join(root, "link.mcl")
	writeWorkspaceSource(t, filename, "$disk = true\n")
	writeWorkspaceSource(t, external, "$external = false\n")
	if err := os.Symlink(external, link); err != nil {
		t.Fatal(err)
	}
	uri := workspaceTestURI(filename)
	const source = `$item = false
class group {
  if "😀" == "😀" { $item bool = true
  }
  class inner {
    $item = false
  }
}
`
	params := fmt.Sprintf(`{"rootUri":%q}`, workspaceTestURI(root)) // No hierarchical capability.
	close := fmt.Sprintf(`{"jsonrpc":"2.0","method":"textDocument/didClose","params":{"textDocument":{"uri":%q}}}`, uri)
	replies := serveReferenceSessionWithParams(t, params,
		documentSymbolQuery("saved", uri),
		openReferenceDocument(uri, 1, source), documentSymbolQuery("buffer", uri),
		changeReferenceDocument(uri, 2, "$edited = []"), documentSymbolQuery("edited", uri),
		close, documentSymbolQuery("closed", uri),
		documentSymbolQuery("symlink", workspaceTestURI(link)),
		documentSymbolQuery("external", workspaceTestURI(external)),
		documentSymbolQuery("invalid", ""),
	)
	checkDocumentSymbols(t, replies["buffer"], []symbolInformation{
		{Name: "item", Kind: 13, Location: location{URI: uri, Range: outlineRange(0, 1, 0, 5)}},
		{Name: "group", Kind: 5, Location: location{URI: uri, Range: outlineRange(1, 6, 1, 11)}},
		{Name: "item", Kind: 13, Location: location{URI: uri, Range: outlineRange(2, 21, 2, 25)}, ContainerName: "group"},
		{Name: "inner", Kind: 5, Location: location{URI: uri, Range: outlineRange(4, 8, 4, 13)}, ContainerName: "group"},
		{Name: "item", Kind: 13, Location: location{URI: uri, Range: outlineRange(5, 5, 5, 9)}, ContainerName: "inner"},
	})
	checkDocumentSymbols(t, replies["edited"], []symbolInformation{
		{Name: "edited", Kind: 13, Location: location{URI: uri, Range: outlineRange(0, 1, 0, 7)}},
	})
	wantDisk := []symbolInformation{{Name: "disk", Kind: 13, Location: location{URI: uri, Range: outlineRange(0, 1, 0, 5)}}}
	checkDocumentSymbols(t, replies["saved"], wantDisk)
	checkDocumentSymbols(t, replies["closed"], wantDisk)
	checkDocumentSymbols(t, replies["symlink"], []symbolInformation{})
	checkDocumentSymbols(t, replies["external"], []symbolInformation{})
	checkRPCError(t, replies["invalid"], `"invalid"`, codeInvalidParams)
}

func checkDocumentSymbols[T documentSymbol | symbolInformation](t *testing.T, reply testReply, want []T) {
	t.Helper()
	var got []T
	if err := json.Unmarshal(reply.Result, &got); err != nil || reply.Error != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("symbols for %s: got %s (decode error: %v, RPC error: %+v), want %+v", reply.ID, reply.Result, err, reply.Error, want)
	}
}
