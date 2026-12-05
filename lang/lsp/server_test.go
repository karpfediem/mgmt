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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestServeLifecycle(t *testing.T) {
	var in, out bytes.Buffer
	for _, body := range []string{
		`{"jsonrpc":"2.0","id":"early","method":"textDocument/hover"}`,
		`{"jsonrpc":"2.0","id":"setup","method":"initialize","params":{"capabilities":{}}}`,
		`{"jsonrpc":"2.0","method":"initialized","params":{}}`,
		`{"jsonrpc":"2.0","method":"textDocument/didOpen","params":{"textDocument":{"uri":"untitled:MCL","languageId":"mcl","version":1,"text":"$x = \"é😀\" @"}}}`,
		`{"jsonrpc":"2.0","method":"textDocument/didChange","params":{"textDocument":{"uri":"untitled:MCL","version":2},"contentChanges":[{"range":{"start":{"line":0,"character":0},"end":{"line":0,"character":0}},"text":""}]}}`,
		`{"jsonrpc":"2.0","method":"textDocument/didChange","params":{"textDocument":{"uri":"untitled:MCL","version":2},"contentChanges":[{"text":"import \"missing-module\"\npanic(\"do not run this\")"}]}}`,
		`{"jsonrpc":"2.0","method":"textDocument/didChange","params":{"textDocument":{"uri":"untitled:MCL","version":1},"contentChanges":[{"text":"@"}]}}`,
		`{"jsonrpc":"2.0","method":"textDocument/didChange","params":{"textDocument":{"uri":"untitled:MCL","version":3},"contentChanges":[{"text":"@"}]}}`,
		`{"jsonrpc":"2.0","method":"textDocument/didClose","params":{"textDocument":{"uri":"untitled:MCL"}}}`,
		`{"jsonrpc":"2.0","method":"textDocument/didChange","params":{"textDocument":{"uri":"untitled:MCL","version":4},"contentChanges":[{"text":"@"}]}}`,
		`{"jsonrpc":"2.0","method":"experimental/notification"}`,
		`{"jsonrpc":"2.0","id":9007199254740993,"method":"textDocument/hover"}`,
		`{"jsonrpc":"2.0","id":5,"method":"shutdown"}`,
		`{"jsonrpc":"2.0","id":6,"method":"textDocument/hover"}`,
		`{"jsonrpc":"2.0","method":"textDocument/didOpen","params":{"textDocument":{"uri":"untitled:MCL","version":1,"text":"@"}}}`,
		`{"jsonrpc":"2.0","method":"exit"}`,
	} {
		fmt.Fprintf(&in, "Content-Length: %d\r\n\r\n%s", len(body), body)
	}
	in.WriteString("unread after exit")
	if err := Serve(context.Background(), "test-build", &in, &out, nil); err != nil {
		t.Fatal(err)
	}

	replies := testReplies(t, &out)
	if len(replies) != 9 {
		t.Fatalf("got %d replies, want 9: %+v", len(replies), replies)
	}
	checkRPCError(t, replies[0], `"early"`, -32002)

	var init struct {
		Capabilities struct {
			PositionEncoding       string             `json:"positionEncoding"`
			DefinitionProvider     bool               `json:"definitionProvider"`
			ReferencesProvider     bool               `json:"referencesProvider"`
			HoverProvider          bool               `json:"hoverProvider"`
			SemanticTokensProvider json.RawMessage    `json:"semanticTokensProvider"`
			CompletionProvider     *completionOptions `json:"completionProvider"`
			DocumentFormatting     bool               `json:"documentFormattingProvider"`
			RenameProvider         *renameOptions     `json:"renameProvider"`
			TextDocumentSync       struct {
				OpenClose bool `json:"openClose"`
				Change    int  `json:"change"`
				Save      bool `json:"save"`
			} `json:"textDocumentSync"`
		} `json:"capabilities"`
		ServerInfo struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		} `json:"serverInfo"`
	}
	if err := json.Unmarshal(replies[1].Result, &init); err != nil {
		t.Fatalf("initialize result: %v", err)
	}
	if string(replies[1].ID) != `"setup"` || init.ServerInfo.Name != "mgmt" || init.ServerInfo.Version != "test-build" ||
		init.Capabilities.PositionEncoding != "utf-16" || init.Capabilities.CompletionProvider == nil ||
		!init.Capabilities.DocumentFormatting || init.Capabilities.RenameProvider == nil || !init.Capabilities.RenameProvider.PrepareProvider ||
		!init.Capabilities.TextDocumentSync.OpenClose || init.Capabilities.TextDocumentSync.Change != 1 || !init.Capabilities.TextDocumentSync.Save ||
		!init.Capabilities.DefinitionProvider || !init.Capabilities.ReferencesProvider || !init.Capabilities.HoverProvider ||
		init.Capabilities.SemanticTokensProvider != nil {
		t.Fatalf("unexpected initialize response: %+v", replies[1])
	}
	if !slices.Contains(init.Capabilities.CompletionProvider.TriggerCharacters, ":") {
		t.Fatalf("missing colon completion trigger: %+v", init.Capabilities.CompletionProvider)
	}

	open := checkDiagnostics(t, replies[2], "untitled:MCL", "1")
	if len(open) != 1 || open[0].Range != (sourceRange{Start: position{0, 11}, End: position{0, 12}}) ||
		open[0].Severity != 1 || !strings.Contains(open[0].Message, "unrecognized") {
		t.Fatalf("unexpected open diagnostics: %+v", open)
	}
	if fixed := checkDiagnostics(t, replies[3], "untitled:MCL", "2"); len(fixed) != 0 {
		t.Fatalf("untitled buffer should clear its syntax diagnostics without a compiler input: %+v", fixed)
	}
	if broken := checkDiagnostics(t, replies[4], "untitled:MCL", "3"); len(broken) != 1 {
		t.Fatalf("invalid edit should publish a diagnostic: %+v", broken)
	}
	if closed := checkDiagnostics(t, replies[5], "untitled:MCL", ""); len(closed) != 0 {
		t.Fatalf("close should clear diagnostics: %+v", closed)
	}
	checkRPCError(t, replies[6], "9007199254740993", -32602)
	if string(replies[7].ID) != "5" || string(replies[7].Result) != "null" || replies[7].Error != nil {
		t.Fatalf("unexpected shutdown response: %+v", replies[7])
	}
	checkRPCError(t, replies[8], "6", -32600)
}

func TestServeVariableReferences(t *testing.T) {
	const uri = "file:///references/main.mcl"
	replies := serveReferenceSession(t,
		openReferenceDocument(uri, 1, "$x = true\nif \"é😀\" == func($x str) { $x }(\"hello\") {}\nif $x {}\n"),
		referenceQuery("inner-def", "definition", uri, 1, 27), // The '$' is part of the use.
		referenceQuery("inner-type", "hover", uri, 1, 28),
		referenceQuery("outer-def", "definition", uri, 2, 4),
		referenceQuery("outer-type", "hover", uri, 2, 4),
		referenceQuery("split-surrogate", "definition", uri, 1, 6),
		referenceQuery("not-variable", "hover", uri, 1, 8),
	)
	checkReferenceLocation(t, replies["inner-def"], uri, sourceRange{Start: position{1, 18}, End: position{1, 19}})
	checkReferenceHover(t, replies["inner-type"], "str")
	checkReferenceLocation(t, replies["outer-def"], uri, sourceRange{Start: position{0, 1}, End: position{0, 2}})
	checkReferenceHover(t, replies["outer-type"], "bool")
	checkReferenceNull(t, replies["split-surrogate"])
	checkReferenceNull(t, replies["not-variable"])
}

func TestServeResourceMetaHover(t *testing.T) {
	const uri = "file:///references/meta.mcl"
	const text = `$enabled = true
print "😀" { Meta : timeout => 1000, Meta:hidden => $enabled ?: true, }
# Meta:timeout
print "Meta:hidden" {}
`
	replies := serveReferenceSession(t,
		openReferenceDocument(uri, 1, text),
		referenceQuery("timeout", "hover", uri, 1, 22),
		referenceQuery("hidden", "hover", uri, 1, 43),
		referenceQuery("namespace", "hover", uri, 1, 14),
		referenceQuery("colon", "hover", uri, 1, 18),
		referenceQuery("variable", "hover", uri, 1, 54),
		referenceQuery("comment", "hover", uri, 2, 8),
		referenceQuery("literal", "hover", uri, 3, 13),
		changeReferenceDocument(uri, 2, "$enabled = true\nprint \"changed\" { Meta:missing => false, }\n"),
		referenceQuery("unknown", "hover", uri, 1, 24),
	)
	checkMetaHover(t, replies["timeout"], "timeout", "int", 1, 20, 27)
	checkMetaHover(t, replies["hidden"], "hidden", "bool", 1, 42, 48)
	checkMetaHover(t, replies["namespace"], "timeout", "int", 1, 13, 17)
	checkReferenceHover(t, replies["variable"], "bool")
	for _, id := range []string{"colon", "comment", "literal", "unknown"} {
		checkReferenceNull(t, replies[id])
	}
}

func TestServeWorkspaceResourceMetaHover(t *testing.T) {
	root := t.TempDir()
	filename := filepath.Join(root, "main.mcl")
	writeWorkspaceSource(t, filename, "print \"x\" { Meta:hidden => $missing, }\n")
	params := fmt.Sprintf(`{"rootUri":%q}`, workspaceTestURI(root))
	replies := serveReferenceSessionWithParams(t, params,
		referenceQuery("hidden", "hover", workspaceTestURI(filename), 0, 18),
	)
	checkMetaHover(t, replies["hidden"], "hidden", "bool", 0, 17, 23)
}

func checkMetaHover(t *testing.T, reply testReply, property, typ string, line, start, end int) {
	t.Helper()
	want := sourceRange{Start: position{line, start}, End: position{line, end}}
	var got hover
	if err := json.Unmarshal(reply.Result, &got); err != nil || reply.Error != nil ||
		got.Range == nil || *got.Range != want || got.Contents.Kind != "markdown" ||
		!strings.Contains(got.Contents.Value, "\nMeta:"+property+"\n") ||
		!strings.Contains(got.Contents.Value, "**Type:** `"+typ+"`") {
		t.Errorf("hover %s: want Meta:%s (%s) at %+v, got %s (RPC error: %+v)", reply.ID, property, typ, want, reply.Result, reply.Error)
	}
}

func TestServeFindReferences(t *testing.T) {
	const uri = "file:///references/main.mcl"
	const text = `$x = "outer"
$unused = true
if true == func($x str) { "🦊 ${x}" == $x }("inner") {}
print ["🦊 ${x}", $x] {}
`
	parameter := []location{
		referenceLocation(uri, 2, 17, 18), // Parameter declaration, without '$'.
		referenceLocation(uri, 2, 32, 33), // Interpolation, after a surrogate pair.
		referenceLocation(uri, 2, 39, 41), // Plain use includes '$'.
	}
	outer := []location{
		referenceLocation(uri, 0, 1, 2),
		referenceLocation(uri, 3, 13, 14),
		referenceLocation(uri, 3, 18, 20),
	}
	cases := []struct {
		id      string
		cursor  position
		include bool
		want    []location
	}{
		{"parameter-declaration", position{2, 17}, true, parameter},
		{"parameter-interpolation", position{2, 32}, true, parameter},
		{"parameter-plain", position{2, 39}, true, parameter},
		{"parameter-no-declaration", position{2, 39}, false, parameter[1:]},
		{"outer-declaration", position{0, 1}, true, outer},
		{"outer-interpolation", position{3, 13}, true, outer},
		{"outer-plain", position{3, 19}, true, outer},
		{"outer-no-declaration", position{0, 1}, false, outer[1:]},
		{"unused", position{1, 1}, true, []location{referenceLocation(uri, 1, 1, 7)}},
		{"unused-no-declaration", position{1, 1}, false, nil},
		{"split-surrogate", position{2, 28}, true, nil},
		{"interpolation-delimiter", position{2, 31}, true, nil},
	}
	messages := []string{openReferenceDocument(uri, 1, text)}
	for _, tc := range cases {
		messages = append(messages, findReferenceQuery(tc.id, uri, tc.cursor, tc.include))
	}
	replies := serveReferenceSession(t, messages...)
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			checkReferenceLocations(t, replies[tc.id], tc.want...)
		})
	}
}

func TestServeFindReferencesRequiresContext(t *testing.T) {
	const uri = "file:///references/main.mcl"
	cases := []struct{ id, context string }{
		{"missing-context", ""},
		{"null-context", `,"context":null`},
		{"missing-flag", `,"context":{}`},
		{"null-flag", `,"context":{"includeDeclaration":null}`},
		{"non-boolean-flag", `,"context":{"includeDeclaration":"false"}`},
	}
	messages := []string{openReferenceDocument(uri, 1, "$value = true\n")}
	for _, tc := range cases {
		messages = append(messages, fmt.Sprintf(`{"jsonrpc":"2.0","id":%q,"method":"textDocument/references","params":{"textDocument":{"uri":%q},"position":{"line":0,"character":1}%s}}`, tc.id, uri, tc.context))
	}
	replies := serveReferenceSession(t, messages...)
	for _, tc := range cases {
		checkRPCError(t, replies[tc.id], strconv.Quote(tc.id), -32602)
	}
}

func TestServeVariableReferencesSnapshots(t *testing.T) {
	const main = "file:///reference%20test/main.mcl"
	const dep = "file:///reference%20test/dep.mcl"
	replies := serveReferenceSession(t,
		openReferenceDocument(main, 1, "import \"dep.mcl\" as dep\nif $dep.value == $dep.value {}\n"),
		referenceQuery("not-open", "definition", main, 1, 8),
		openReferenceDocument("file://remote.example/reference%20test/dep.mcl", 1, "$value = true\n"),
		referenceQuery("remote-uri", "definition", main, 1, 8),
		openReferenceDocument(dep, 2, "$value = true\n"),
		referenceQuery("before-def", "definition", main, 1, 8),
		referenceQuery("before-type", "hover", main, 1, 8),
		findReferenceQuery("before-references", main, position{1, 8}, true),
		changeReferenceDocument(dep, 1, "@"),
		referenceQuery("stale-change", "hover", main, 1, 8),
		changeReferenceDocument(dep, 3, "@"),
		referenceQuery("broken-def", "definition", main, 1, 8),
		referenceQuery("broken-type", "hover", main, 1, 8),
		changeReferenceDocument(dep, 4, "# moved and changed type\n$value = \"hello\"\n"),
		referenceQuery("repaired-def", "definition", main, 1, 8),
		referenceQuery("repaired-type", "hover", main, 1, 8),
		changeReferenceDocument(main, 2, "import \"dep.mcl\" as dep\nif $dep.value {}\n"),
		referenceQuery("type-error-def", "definition", main, 1, 8),
		referenceQuery("type-error-type", "hover", main, 1, 8),
		findReferenceQuery("type-error-references", main, position{1, 8}, true),
		fmt.Sprintf(`{"jsonrpc":"2.0","method":"textDocument/didClose","params":{"textDocument":{"uri":%q}}}`, dep),
		referenceQuery("closed-def", "definition", main, 1, 8),
		findReferenceQuery("closed-references", main, position{1, 8}, true),
	)
	checkReferenceLocation(t, replies["before-def"], dep, sourceRange{Start: position{0, 1}, End: position{0, 6}})
	checkReferenceHover(t, replies["before-type"], "bool")
	checkReferenceHover(t, replies["stale-change"], "bool")
	moved := sourceRange{Start: position{1, 1}, End: position{1, 6}}
	checkReferenceLocation(t, replies["repaired-def"], dep, moved)
	checkReferenceHover(t, replies["repaired-type"], "str")
	checkReferenceLocation(t, replies["type-error-def"], dep, moved)
	checkReferenceLocations(t, replies["before-references"],
		referenceLocation(dep, 0, 1, 6), referenceLocation(main, 1, 3, 13), referenceLocation(main, 1, 17, 27))
	checkReferenceLocations(t, replies["type-error-references"],
		referenceLocation(dep, 1, 1, 6), referenceLocation(main, 1, 3, 13))
	checkReferenceLocations(t, replies["closed-references"])
	for _, id := range []string{"not-open", "remote-uri", "broken-def", "broken-type", "type-error-type", "closed-def"} {
		checkReferenceNull(t, replies[id])
	}
}

func TestServeWorkspaceRootFallback(t *testing.T) {
	root := t.TempDir()
	main := workspaceTestURI(filepath.Join(root, "launch.mcl"))
	depPath := filepath.Join(root, "dep.mcl")
	dep := workspaceTestURI(depPath)
	writeWorkspaceSource(t, depPath, "$value = \"saved\"\n")
	localRoot := workspaceTestURI(root)
	for _, tt := range []struct {
		name, params string
		disk         bool
	}{
		{"absent", `{}`, false},
		{"remote file host", `{"rootUri":"file://remote.example/project"}`, false},
		{"non-file folder", `{"workspaceFolders":[{"uri":"vscode-remote://host/project","name":"remote"}]}`, false},
		{"missing root", fmt.Sprintf(`{"rootUri":%q}`, workspaceTestURI(filepath.Join(root, "missing"))), false},
		{"root URI", fmt.Sprintf(`{"rootUri":%q}`, localRoot), true},
		{"null folders", fmt.Sprintf(`{"rootUri":%q,"workspaceFolders":null}`, localRoot), true},
		{"empty folders", fmt.Sprintf(`{"rootUri":%q,"workspaceFolders":[]}`, localRoot), true},
		{"ignore initialization options", fmt.Sprintf(`{"rootUri":%q,"initializationOptions":{"entrypoint":42}}`, localRoot), true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			replies := serveReferenceSessionWithParams(t, tt.params,
				openReferenceDocument(main, 1, "import \"dep.mcl\" as dep\nif $dep.value == $dep.value {}\n"),
				referenceQuery("unopened", "definition", main, 1, 8),
				openReferenceDocument(dep, 1, "$value = true\n"),
				referenceQuery("open", "hover", main, 1, 8),
				fmt.Sprintf(`{"jsonrpc":"2.0","method":"textDocument/didClose","params":{"textDocument":{"uri":%q}}}`, dep),
				referenceQuery("closed", "hover", main, 1, 8),
			)
			if reply := replies["init"]; reply.Error != nil || len(reply.Result) == 0 {
				t.Fatalf("initialize: %+v", reply)
			}
			checkReferenceHover(t, replies["open"], "bool")
			if tt.disk {
				checkReferenceLocation(t, replies["unopened"], dep, referenceLocation(dep, 0, 1, 6).Range)
				checkReferenceHover(t, replies["closed"], "str")
			} else {
				checkReferenceNull(t, replies["unopened"])
				checkReferenceNull(t, replies["closed"])
			}
		})
	}
}

func TestServeWorkspaceFoldersTakePrecedence(t *testing.T) {
	first, second, legacy := t.TempDir(), t.TempDir(), t.TempDir()
	paths := []string{first, second, legacy}
	for _, dir := range paths {
		writeWorkspaceSource(t, filepath.Join(dir, "run.mcl"), "import \"dep.mcl\" as dep\nif $dep.value == $dep.value {}\n")
		writeWorkspaceSource(t, filepath.Join(dir, "dep.mcl"), "$value = 42\n")
	}
	params := fmt.Sprintf(`{"rootUri":%q,"workspaceFolders":[{"uri":%q,"name":"first"},{"uri":"file://remote.example/project","name":"remote"},{"uri":%q,"name":"second"}]}`,
		workspaceTestURI(legacy), workspaceTestURI(first), workspaceTestURI(second))
	var queries []string
	for i, dir := range paths {
		queries = append(queries, referenceQuery(strconv.Itoa(i), "definition", workspaceTestURI(filepath.Join(dir, "run.mcl")), 1, 8))
	}
	replies := serveReferenceSessionWithParams(t, params, queries...)
	for i, dir := range paths[:2] {
		dep := workspaceTestURI(filepath.Join(dir, "dep.mcl"))
		checkReferenceLocation(t, replies[strconv.Itoa(i)], dep, referenceLocation(dep, 0, 1, 6).Range)
	}
	checkReferenceNull(t, replies["2"])
}

func TestServeWorkspaceReportsOversizedQuery(t *testing.T) {
	root := t.TempDir()
	small, large := filepath.Join(root, "small.mcl"), filepath.Join(root, "large.mcl")
	writeWorkspaceSource(t, small, "$value = true\nif $value {}\n")
	writeWorkspaceSource(t, large, strings.Repeat("#", workspaceMaxSourceSize+1))
	params := fmt.Sprintf(`{"rootUri":%q}`, workspaceTestURI(root))
	replies := serveReferenceSessionWithParams(t, params,
		findReferenceQuery("oversized", workspaceTestURI(large), position{}, true),
		referenceQuery("unrelated", "hover", workspaceTestURI(small), 1, 4),
	)
	checkRPCError(t, replies["oversized"], `"oversized"`, -32803)
	checkReferenceHover(t, replies["unrelated"], "bool")
}

func openReferenceDocument(uri string, version int, text string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","method":"textDocument/didOpen","params":{"textDocument":{"uri":%q,"languageId":"mcl","version":%d,"text":%q}}}`, uri, version, text)
}

func changeReferenceDocument(uri string, version int, text string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","method":"textDocument/didChange","params":{"textDocument":{"uri":%q,"version":%d},"contentChanges":[{"text":%q}]}}`, uri, version, text)
}

func referenceQuery(id, kind, uri string, line, character int) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":%q,"method":"textDocument/%s","params":{"textDocument":{"uri":%q},"position":{"line":%d,"character":%d}}}`, id, kind, uri, line, character)
}

func findReferenceQuery(id, uri string, cursor position, includeDeclaration bool) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":%q,"method":"textDocument/references","params":{"textDocument":{"uri":%q},"position":{"line":%d,"character":%d},"context":{"includeDeclaration":%t}}}`, id, uri, cursor.Line, cursor.Character, includeDeclaration)
}

func serveReferenceSession(t *testing.T, messages ...string) map[string]testReply {
	t.Helper()
	return serveReferenceSessionWithParams(t, `{}`, messages...)
}

func serveReferenceSessionWithParams(t *testing.T, params string, messages ...string) map[string]testReply {
	t.Helper()
	var in, out bytes.Buffer
	init := fmt.Sprintf(`{"jsonrpc":"2.0","id":"init","method":"initialize","params":%s}`, params)
	fmt.Fprintf(&in, "Content-Length: %d\r\n\r\n%s", len(init), init)
	for _, body := range messages {
		fmt.Fprintf(&in, "Content-Length: %d\r\n\r\n%s", len(body), body)
	}
	if err := Serve(context.Background(), "", &in, &out, nil); err != nil {
		t.Fatal(err)
	}
	replies := make(map[string]testReply)
	for _, reply := range testReplies(t, &out) {
		if len(reply.ID) == 0 { // Syntax diagnostics are tested separately.
			continue
		}
		var id string
		if err := json.Unmarshal(reply.ID, &id); err != nil {
			t.Fatalf("unexpected id %s: %v", reply.ID, err)
		}
		replies[id] = reply
	}
	return replies
}

func checkReferenceLocation(t *testing.T, reply testReply, uri string, span sourceRange) {
	t.Helper()
	var got location
	if err := json.Unmarshal(reply.Result, &got); err != nil || reply.Error != nil || got != (location{URI: uri, Range: span}) {
		t.Errorf("definition %s: want %s %+v, got %s (RPC error: %+v)", reply.ID, uri, span, reply.Result, reply.Error)
	}
}

func referenceLocation(uri string, line, start, end int) location {
	return location{URI: uri, Range: sourceRange{Start: position{line, start}, End: position{line, end}}}
}

func checkReferenceLocations(t *testing.T, reply testReply, want ...location) {
	t.Helper()
	var got []location
	if err := json.Unmarshal(reply.Result, &got); err != nil || reply.Error != nil || !slices.Equal(got, want) {
		t.Errorf("references %s: want %+v, got %s (RPC error: %+v)", reply.ID, want, reply.Result, reply.Error)
	}
}

func checkReferenceHover(t *testing.T, reply testReply, want string) {
	t.Helper()
	var got hover
	if err := json.Unmarshal(reply.Result, &got); err != nil || reply.Error != nil || got.Contents.Value != want {
		t.Errorf("hover %s: want %q, got %s (RPC error: %+v)", reply.ID, want, reply.Result, reply.Error)
	}
}

func checkReferenceNull(t *testing.T, reply testReply) {
	t.Helper()
	if string(reply.Result) != "null" || reply.Error != nil {
		t.Errorf("request %s: want null, got %s (RPC error: %+v)", reply.ID, reply.Result, reply.Error)
	}
}

func TestServeRejectsMalformedMessages(t *testing.T) {
	var in, out bytes.Buffer
	for _, body := range []string{
		`{"jsonrpc":`,
		`[]`,
		`{"jsonrpc":"2.0","id":false,"method":"initialize"}`,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":null}`,
		`{"jsonrpc":"2.0","id":2,"method":"initialize","params":{}}`,
	} {
		fmt.Fprintf(&in, "content-length: %d\r\nContent-Type: application/vscode-jsonrpc; charset=utf-8\r\n\r\n%s", len(body), body)
	}
	if err := Serve(context.Background(), "", &in, &out, nil); err != nil {
		t.Fatal(err)
	}
	replies := testReplies(t, &out)
	if len(replies) != 5 {
		t.Fatalf("got %d replies, want 5: %+v", len(replies), replies)
	}
	checkRPCError(t, replies[0], "null", -32700)
	checkRPCError(t, replies[1], "null", -32600)
	checkRPCError(t, replies[2], "null", -32600)
	checkRPCError(t, replies[3], "1", -32602)
	if string(replies[4].ID) != "2" || replies[4].Error != nil || len(replies[4].Result) == 0 {
		t.Fatalf("valid request should succeed after invalid messages: %+v", replies[4])
	}
}

func TestServeWatchSavedDependencies(t *testing.T) {
	for _, supported := range []bool{false, true} {
		t.Run(fmt.Sprintf("dynamic registration=%t", supported), func(t *testing.T) {
			f := newWorkspaceFixture(t)
			main, dep := workspaceTestURI(f.main), workspaceTestURI(f.dep)
			send, receive := serveWorkspaceTrace(t)
			send(t, fmt.Sprintf(`{"jsonrpc":"2.0","id":"init","method":"initialize","params":{"rootUri":%q,"capabilities":{"workspace":{"didChangeWatchedFiles":{"dynamicRegistration":%t}}}}}`, workspaceTestURI(f.root), supported))
			if reply := receive(t); string(reply.ID) != `"init"` || reply.Error != nil {
				t.Fatalf("initialize: %+v", reply)
			}
			send(t, workspaceInitialized)
			if supported {
				request := receive(t)
				if request.Method != "client/registerCapability" || len(request.ID) == 0 {
					t.Fatalf("expected a file watcher registration request, got %+v", request)
				}
				var params struct {
					Registrations []struct {
						Method          string `json:"method"`
						RegisterOptions struct {
							Watchers []struct {
								GlobPattern string `json:"globPattern"`
							} `json:"watchers"`
						} `json:"registerOptions"`
					} `json:"registrations"`
				}
				if err := json.Unmarshal(request.Params, &params); err != nil {
					t.Fatal(err)
				}
				if len(params.Registrations) != 1 || params.Registrations[0].Method != "workspace/didChangeWatchedFiles" {
					t.Fatalf("unexpected watcher registration: %s", request.Params)
				}
				var patterns []string
				for _, watcher := range params.Registrations[0].RegisterOptions.Watchers {
					patterns = append(patterns, watcher.GlobPattern)
				}
				if !slices.Equal(patterns, []string{"**/*.mcl", "**/metadata.yaml"}) {
					t.Fatalf("expected compiler input globs, got %v", patterns)
				}
				send(t, fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":null}`, request.ID))
			}

			send(t, openReferenceDocument(main, 4, workspaceMain))
			if got := checkDiagnostics(t, receive(t), main, "4"); len(got) != 0 {
				t.Fatalf("initial diagnostics: %+v", got)
			}
			if !supported {
				return
			}
			writeWorkspaceSource(t, f.dep, "$value = $missing\n")
			send(t, fmt.Sprintf(`{"jsonrpc":"2.0","method":"workspace/didChangeWatchedFiles","params":{"changes":[{"uri":%q,"type":2}]}}`, dep))
			if got := checkDiagnostics(t, receive(t), main, "4"); len(got) != 1 || got[0].Range.Start.Line != 0 ||
				!strings.Contains(got[0].Message, "$missing") {
				t.Fatalf("saved dependency diagnostic not anchored at its import: %+v", got)
			}
			writeWorkspaceSource(t, f.dep, workspaceDepSaved)
			send(t, fmt.Sprintf(`{"jsonrpc":"2.0","method":"textDocument/didSave","params":{"textDocument":{"uri":%q}}}`, main))
			if got := checkDiagnostics(t, receive(t), main, "4"); len(got) != 0 {
				t.Fatalf("saved dependency repair did not clear the importer: %+v", got)
			}
		})
	}
}

func TestServeExternalModuleWatches(t *testing.T) {
	t.Setenv(moduleRootsEnv, "")
	base := t.TempDir()
	workspace, other := filepath.Join(base, "workspace"), filepath.Join(base, "other")
	modules := filepath.Join(base, "workspace #modules") // Shares a path prefix, but not a subtree.
	extra, replacement := filepath.Join(base, "extra"), filepath.Join(base, "replacement")
	const mainSource = "import \"git://example.com/tool\" as tool\n$value = $tool.id\n"
	const saved = "$id = 1\n"
	main := workspaceTestURI(putDiscoveryInput(t, workspace, "main.mcl", mainSource))
	putDiscoveryInput(t, modules, "example.com/tool/metadata.yaml", "main: entry.mcl\n")
	putDiscoveryInput(t, modules, "example.com/tool/entry.mcl", saved)

	send, receive := serveWorkspaceTrace(t)
	send(t, fmt.Sprintf(`{"jsonrpc":"2.0","id":"init","method":"initialize","params":{"workspaceFolders":[{"uri":%q,"name":"workspace"},{"uri":%q,"name":"other"}],"capabilities":{"workspace":{"didChangeWatchedFiles":{"dynamicRegistration":true,"relativePatternSupport":true}}},"initializationOptions":{"moduleRoots":[%q,%q,%q,%q,%q,%q]}}}`,
		workspaceTestURI(workspace), workspaceTestURI(other), modules, modules+string(filepath.Separator), ".", filepath.Join(other, "nested"), filepath.Join(modules, "nested"), filepath.VolumeName(base)+string(filepath.Separator)))
	if reply := receive(t); string(reply.ID) != `"init"` || reply.Error != nil {
		t.Fatalf("initialize: %+v", reply)
	}
	send(t, workspaceInitialized)
	if reply := receive(t); reply.Method != "client/registerCapability" || len(reply.ID) == 0 {
		t.Fatalf("workspace watcher registration: %+v", reply)
	}
	registeredBase, moduleID := checkExternalWatchRegistration(t, receive(t), modules)
	send(t, openReferenceDocument(main, 1, mainSource))
	if got := checkDiagnostics(t, receive(t), main, "1"); len(got) != 0 {
		t.Fatalf("initial diagnostics: %+v", got)
	}

	dep := filepath.Join(localFilePath(registeredBase), "example.com", "tool", "entry.mcl")
	change := fmt.Sprintf(`{"jsonrpc":"2.0","method":"workspace/didChangeWatchedFiles","params":{"changes":[{"uri":%q,"type":2}]}}`, workspaceTestURI(dep))
	writeWorkspaceSource(t, dep, "$id = $missing\n")
	send(t, change)
	if got := checkDiagnostics(t, receive(t), main, "1"); len(got) != 1 || got[0].Range.Start.Line != 0 ||
		!strings.Contains(got[0].Message, "$missing") {
		t.Fatalf("external saved dependency diagnostic not anchored at its import: %+v", got)
	}
	writeWorkspaceSource(t, dep, saved)
	send(t, change)
	if got := checkDiagnostics(t, receive(t), main, "1"); len(got) != 0 {
		t.Fatalf("external saved dependency repair did not clear the importer: %+v", got)
	}
	send(t, fmt.Sprintf(`{"jsonrpc":"2.0","method":"textDocument/didClose","params":{"textDocument":{"uri":%q}}}`, main))
	checkDiagnostics(t, receive(t), main, "")

	// A configuration edit adds only the new root, even before it exists on disk.
	send(t, externalWatchConfiguration(t, modules, extra))
	_, extraID := checkExternalWatchRegistration(t, receive(t), extra)
	send(t, externalWatchConfiguration(t, extra, modules, extra+string(filepath.Separator)))
	send(t, workspaceInitialized) // Reordering/duplicates and repeated initialized notifications do not churn watches.
	send(t, `{"jsonrpc":"2.0","id":"barrier","method":"unknown"}`)
	checkRPCError(t, receive(t), `"barrier"`, -32601)

	send(t, externalWatchConfiguration(t, extra, replacement))
	checkExternalWatchUnregistration(t, receive(t), moduleID)
	_, replacementID := checkExternalWatchRegistration(t, receive(t), replacement)
	send(t, externalWatchConfiguration(t))
	checkExternalWatchUnregistration(t, receive(t), extraID, replacementID)
}

func TestServeExternalModuleWatchesNegotiation(t *testing.T) {
	t.Setenv(moduleRootsEnv, "")
	workspace, external := t.TempDir(), t.TempDir()
	volume := filepath.VolumeName(workspace) + string(filepath.Separator)
	nested := filepath.Join(workspace, "modules")
	for _, tt := range []struct {
		name, workspace, configured, relativeWatch string
		dynamic, relative, workspaceWatch, mixed   bool
	}{
		{name: "legacy", workspace: workspace, configured: external, dynamic: true, workspaceWatch: true},
		{name: "relative without dynamic", workspace: workspace, configured: external, relative: true},
		{name: "no configured roots", workspace: workspace, dynamic: true, relative: true, workspaceWatch: true},
		{name: "no workspace", configured: external, relativeWatch: external, dynamic: true, relative: true},
		{name: "volume workspace", workspace: volume, configured: external, relativeWatch: external, dynamic: true, relative: true},
		{name: "mixed volume workspace", workspace: workspace, configured: nested, relativeWatch: nested, dynamic: true, relative: true, mixed: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rootURI := ""
			if tt.workspace != "" {
				rootURI = workspaceTestURI(tt.workspace)
			}
			roots := fmt.Sprintf(`"rootUri":%q`, rootURI)
			if tt.mixed {
				roots = fmt.Sprintf(`"workspaceFolders":[{"uri":%q,"name":"workspace"},{"uri":%q,"name":"volume"}]`, rootURI, workspaceTestURI(volume))
			}
			var in, out bytes.Buffer
			for _, body := range []string{
				fmt.Sprintf(`{"jsonrpc":"2.0","id":"init","method":"initialize","params":{%s,"capabilities":{"workspace":{"didChangeWatchedFiles":{"dynamicRegistration":%t,"relativePatternSupport":%t}}}}}`, roots, tt.dynamic, tt.relative),
				externalWatchConfiguration(t, tt.configured),
				`{"jsonrpc":"2.0","id":"before","method":"unknown"}`,
				workspaceInitialized,
				workspaceInitialized,
				`{"jsonrpc":"2.0","id":"shutdown","method":"shutdown"}`,
			} {
				fmt.Fprintf(&in, "Content-Length: %d\r\n\r\n%s", len(body), body)
			}
			if err := Serve(t.Context(), "", &in, &out, nil); err != nil {
				t.Fatal(err)
			}
			replies := testReplies(t, &out)
			want := 3
			if tt.workspaceWatch || tt.relativeWatch != "" {
				want++
			}
			if len(replies) != want || string(replies[0].ID) != `"init"` || replies[0].Error != nil ||
				string(replies[want-1].ID) != `"shutdown"` || replies[want-1].Error != nil {
				t.Fatalf("expected %d replies including initialize and shutdown, got %+v", want, replies)
			}
			checkRPCError(t, replies[1], `"before"`, -32601) // No registration until initialized.
			if tt.workspaceWatch && replies[2].Method != "client/registerCapability" {
				t.Fatalf("workspace watcher registration: %+v", replies[2])
			}
			if tt.relativeWatch != "" {
				checkExternalWatchRegistration(t, replies[2], tt.relativeWatch)
			}
		})
	}
}

func externalWatchConfiguration(t *testing.T, roots ...string) string {
	t.Helper()
	raw, err := json.Marshal(roots)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf(`{"jsonrpc":"2.0","method":"workspace/didChangeConfiguration","params":{"settings":{"mcl":{"moduleRoots":%s}}}}`, raw)
}

func checkExternalWatchRegistration(t *testing.T, reply testReply, root string) (baseURI, id string) {
	t.Helper()
	var params struct {
		Registrations []struct {
			ID, Method      string
			RegisterOptions struct {
				Watchers []struct {
					GlobPattern struct{ BaseURI, Pattern string }
				}
			}
		}
	}
	if reply.Method != "client/registerCapability" || len(reply.ID) == 0 ||
		json.Unmarshal(reply.Params, &params) != nil || len(params.Registrations) != 1 {
		t.Fatalf("expected one external watcher registration, got %+v (%s)", reply, reply.Params)
	}
	reg := params.Registrations[0]
	if reg.ID == "" || reg.Method != "workspace/didChangeWatchedFiles" || len(reg.RegisterOptions.Watchers) != 2 {
		t.Fatalf("unexpected external watcher registration: %s", reply.Params)
	}
	wantURI := workspaceTestURI(root)
	var patterns []string
	for _, watcher := range reg.RegisterOptions.Watchers {
		glob := watcher.GlobPattern
		if glob.BaseURI != wantURI {
			t.Fatalf("expected relative pattern based at %s, got %+v", wantURI, glob)
		}
		baseURI = glob.BaseURI
		patterns = append(patterns, glob.Pattern)
	}
	slices.Sort(patterns)
	if !slices.Equal(patterns, []string{"**/*.mcl", "**/metadata.yaml"}) {
		t.Fatalf("expected relative compiler input globs, got %v", patterns)
	}
	return baseURI, reg.ID
}

func checkExternalWatchUnregistration(t *testing.T, reply testReply, ids ...string) {
	t.Helper()
	var params struct {
		Unregistrations []struct{ ID, Method string } `json:"unregisterations"`
	}
	if reply.Method != "client/unregisterCapability" || len(reply.ID) == 0 ||
		json.Unmarshal(reply.Params, &params) != nil || len(params.Unregistrations) != len(ids) {
		t.Fatalf("expected watcher unregistration for %v, got %+v (%s)", ids, reply, reply.Params)
	}
	var got []string
	for _, reg := range params.Unregistrations {
		if reg.Method != "workspace/didChangeWatchedFiles" {
			t.Fatalf("unexpected watcher unregistration: %s", reply.Params)
		}
		got = append(got, reg.ID)
	}
	slices.Sort(got)
	slices.Sort(ids)
	if !slices.Equal(got, ids) {
		t.Fatalf("expected to unregister watches %v, got %v", ids, got)
	}
}

func TestServeRejectsBrokenTransport(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
		trunc bool
	}{
		{"partial header", "Content-Leng", "reading LSP header", true},
		{"no separator", "Content-Length: 1\r\n", "reading LSP header", true},
		{"empty body", "Content-Length: 1\r\n\r\n", "reading LSP body", true},
		{"partial body", "Content-Length: 5\r\n\r\n{}", "reading LSP body", true},
		{"duplicate length", "Content-Length: 1\r\nContent-Length: 1\r\n\r\n", "duplicate", false},
		{"missing length", "Content-Type: application/vscode-jsonrpc\r\n\r\n", "missing", false},
		{"negative length", "Content-Length: -1\r\n\r\n", "invalid", false},
		{"oversized length", fmt.Sprintf("Content-Length: %d\r\n\r\n", maxBodyBytes+1), "body too large", false},
		{"oversized header", strings.Repeat("Extra: field\r\n", maxHeaderBytes/14+1), "header too large", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer
			err := Serve(context.Background(), "", strings.NewReader(tt.input), &out, nil)
			if err == nil || !strings.Contains(err.Error(), tt.want) || (tt.trunc && !errors.Is(err, io.ErrUnexpectedEOF)) {
				t.Fatalf("got %v, want %q (truncated: %t)", err, tt.want, tt.trunc)
			}
			if out.Len() != 0 {
				t.Fatalf("framing failures must not pollute stdout: %q", out.String())
			}
		})
	}
}

func TestServeExitWithoutShutdown(t *testing.T) {
	body := `{"jsonrpc":"2.0","method":"exit"}`
	in := strings.NewReader(fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(body), body))
	var out bytes.Buffer
	if err := Serve(context.Background(), "", in, &out, nil); err == nil || out.Len() != 0 {
		t.Fatalf("exit without shutdown should return an error without a response, got %v and %q", err, out.String())
	}
}

type testReply struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *responseError  `json:"error"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

func testReplies(t *testing.T, out *bytes.Buffer) []testReply {
	t.Helper()
	var replies []testReply
	for out.Len() > 0 {
		header, err := out.ReadString('\n')
		const prefix = "Content-Length: "
		if err != nil || !strings.HasPrefix(header, prefix) || !strings.HasSuffix(header, "\r\n") {
			t.Fatalf("bad response header %q: %v", header, err)
		}
		length, err := strconv.Atoi(header[len(prefix) : len(header)-2])
		if err != nil || length < 0 {
			t.Fatalf("bad response length in %q", header)
		}
		if blank, err := out.ReadString('\n'); blank != "\r\n" || err != nil {
			t.Fatalf("bad response header separator %q: %v", blank, err)
		}
		body := out.Next(length)
		if len(body) != length {
			t.Fatalf("truncated response: got %d bytes, want %d", len(body), length)
		}
		var reply testReply
		if err := json.Unmarshal(body, &reply); err != nil || reply.JSONRPC != "2.0" {
			t.Fatalf("bad response body %q: %v", body, err)
		}
		replies = append(replies, reply)
	}
	return replies
}

func checkRPCError(t *testing.T, reply testReply, id string, code int) {
	t.Helper()
	if string(reply.ID) != id || len(reply.Result) != 0 || reply.Error == nil || reply.Error.Code != code {
		t.Fatalf("expected error %d for %s, got %+v", code, id, reply)
	}
}

func checkDiagnostics(t *testing.T, reply testReply, uri, version string) []diagnostic {
	t.Helper()
	if reply.Method != "textDocument/publishDiagnostics" || len(reply.ID) != 0 {
		t.Fatalf("expected diagnostics notification, got %+v", reply)
	}
	var params struct {
		URI         string          `json:"uri"`
		Version     json.RawMessage `json:"version"`
		Diagnostics []diagnostic    `json:"diagnostics"`
	}
	if err := json.Unmarshal(reply.Params, &params); err != nil {
		t.Fatal(err)
	}
	if params.URI != uri || string(params.Version) != version || params.Diagnostics == nil {
		t.Fatalf("unexpected diagnostics params: %s", reply.Params)
	}
	return params.Diagnostics
}
