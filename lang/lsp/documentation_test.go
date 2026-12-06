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

func TestServeNativeDocumentationHover(t *testing.T) {
	const uri = "file:///docs/main.mcl"
	for _, tc := range []struct {
		name, text, span string
		want             []string
	}{
		{"module import", "import \"co^nvert\" as cv", "convert", []string{"Stdlib module", "format_bool", "Default namespace"}},
		{"module alias", "import \"convert\" as c^v", "cv", []string{"import \"convert\" as cv", "Stdlib module"}},
		{"qualified member", "import \"convert\" as cv\n$value = \"😀\" + cv . forma^t_bool(true)", "format_bool", []string{"func cv.format_bool(a bool) str", "FormatBool converts a boolean", "lang/core/convert/format_bool.go:"}},
		{"builtin overloads", "$value = le^n(\"hello\")", "len", []string{"func len(str) int", "func len([]?1) int", "func len(map{?1: ?2}) int", "Builtin function"}},
		{"token end", "$value = len^(\"hello\")", "len", []string{"Builtin function"}},
		{"earlier valid builtin before error", "$value = le^n(\"hello\")\n@", "len", []string{"Builtin function"}},
		{"lowered call", "pa^nic(false, \"debug\")", "panic", []string{"func panic(x bool, err str) bool", "Builtin function"}},
		{"resource", "fi^le \"/tmp/native-docs\" {}", "file", []string{"Resource", "FileRes", "Fields"}},
		{"resource field", "file \"/tmp/native-docs\" { pa^th => \"/tmp/native-docs\", }", "path", []string{"path str", "Resource field", "engine/resources/file.go:"}},
		{"resource meta", "file \"/tmp/native-docs\" { Meta:time^out => 1, }", "timeout", []string{"Meta:timeout", "Resource meta-parameter", "int", "engine/metaparams.go:"}},
		{"embedded member", "import \"example\"\n$value = example.native^answer()", "nativeanswer", []string{"func example.nativeanswer()", "Stdlib function", "nativeanswer.mcl:"}},
		{"comment", "# le^n(\"hello\")", "", nil},
		{"string", "$x = \"le^n()\"", "", nil},
		{"type keyword", "$x s^tr = \"value\"", "", nil},
		{"struct key", "$x = struct { le^n => 1, }", "", nil},
		{"variable call", "$x = $le^n(\"hello\")", "", nil},
		{"unresolved member", "import \"convert\" as cv\n$x = cv.format_bol^l(true)", "", nil},
		{"function declaration", "func le^n($v) { $v }", "", nil},
		{"forward shadow after malformed line", "$x = le^n(\"hello\")\n@\nfunc len($v) { $v }", "", nil},
		{"forward shadow", "$x = le^n(\"hello\")\nfunc len($v) { $v }", "", nil},
		{"unrelated nested function", "if true {\nfunc len($v) { $v }\n}\n$x = le^n(\"hello\")", "len", []string{"Builtin function"}},
		{"nested import leaves unrelated outer member visible", "import \"fmt\" as x\nif true {\nimport \"math\" as x\n$value = x.pri^ntf(\"hi\")\n}", "printf", []string{"func x.printf", "Module:** \x60fmt\x60"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text, pos := completionTestCursor(t, tc.text)
			reply := serveReferenceSession(t, openReferenceDocument(uri, 1, text), referenceQuery("doc", "hover", uri, pos.Line, pos.Character))["doc"]
			if tc.span == "" {
				checkReferenceNull(t, reply)
				return
			}
			checkDocumentationHover(t, text, reply, "markdown", tc.span, tc.want...)
		})
	}
}

func TestServeNativeDocumentationFormats(t *testing.T) {
	const uri = "file:///docs/main.mcl"
	const params = `{"capabilities":{"textDocument":{"hover":{"contentFormat":["text/html","plaintext","markdown"]},"completion":{"completionItem":{"documentationFormat":["plaintext","markdown"]}}}}}`
	for _, tc := range []struct {
		text, label, want string
		kind              int
	}{
		{`import "con^vert"`, "convert", "Stdlib module", completionModule},
		{"import \"convert\" as cv\n$value = cv.for^", "format_bool", "func cv.format_bool(a bool) str", completionFunction},
		{"$value = le^", "len", "func len([]?1) int", completionFunction},
		{`file "/tmp/native-docs" { pa^ }`, "path", "path str", completionProperty},
		{`file "/tmp/native-docs" { Meta:ti^ }`, "timeout", "Meta:timeout", completionProperty},
		{`im^`, "import", "", completionKeyword},
	} {
		t.Run(tc.label, func(t *testing.T) {
			text, pos := completionTestCursor(t, tc.text)
			reply := serveReferenceSessionWithParams(t, params, openReferenceDocument(uri, 1, text), completionQuery("doc", uri, pos))["doc"]
			item := needCompletionItem(t, completionTestItems(t, reply), tc.label, tc.kind)
			if tc.want == "" {
				if item.Documentation != nil {
					t.Errorf("unexpected documentation: %+v", item.Documentation)
				}
			} else if item.Documentation == nil || item.Documentation.Kind != "plaintext" ||
				!strings.Contains(item.Documentation.Value, tc.want) || strings.Contains(item.Documentation.Value, "`\x60\x60") {
				t.Errorf("want plaintext documentation containing %q, got %+v", tc.want, item.Documentation)
			}
		})
	}
	text, pos := completionTestCursor(t, `$x = le^n("hello")`)
	reply := serveReferenceSessionWithParams(t, params, openReferenceDocument(uri, 1, text), referenceQuery("doc", "hover", uri, pos.Line, pos.Character))["doc"]
	h := checkDocumentationHover(t, text, reply, "plaintext", "len", "func len(str) int", "Kind: Builtin function")
	if strings.Contains(h.Contents.Value, "`\x60\x60") || strings.Contains(h.Contents.Value, "**") {
		t.Errorf("plaintext hover has Markdown formatting: %q", h.Contents.Value)
	}
}

func TestServeNativeDocumentationClassContracts(t *testing.T) {
	root := t.TempDir()
	provider := filepath.Join(root, "provider.mcl")
	main := filepath.Join(root, "main.mcl")
	params := fmt.Sprintf(`{"rootUri":%q}`, workspaceTestURI(root))
	const class = `class cell($st) {
  $maybe_first = $st->first <|> "default"
  $first str = $st->first
  $items = $st->items
  $other str = (($st)->other) <|> "fallback"
  $active bool = ($st)->active <|> false
}
`
	text, pos := completionTestCursor(t, strings.Replace(class, "$st->first", "$s^t->first", 1))
	writeWorkspaceSource(t, provider, text)
	reply := serveReferenceSessionWithParams(t, params, referenceQuery("doc", "hover", workspaceTestURI(provider), pos.Line, pos.Character))["doc"]
	checkDocumentationHover(t, text, reply, "markdown", "$st", "Class parameter",
		"**Required fields**\n\n- `first` (`str`)\n- `items`\n- `other` (`str`)",
		"**Optional fields**\n\n- `active` (`bool`)")

	text, pos = completionTestCursor(t, "import \"provider.mcl\" as lib\ninclude lib.ce^ll(struct{first => \"demo\", active => true})\n")
	writeWorkspaceSource(t, main, text)
	reply = serveReferenceSessionWithParams(t, params, referenceQuery("doc", "hover", workspaceTestURI(main), pos.Line, pos.Character))["doc"]
	checkDocumentationHover(t, text, reply, "markdown", "lib.cell", "include lib.cell",
		"**Required fields for $st**\n\n- `first` (`str`)\n- `items`\n- `other` (`str`)",
		"**Optional fields for $st**\n\n- `active` (`bool`)")

	text, pos = completionTestCursor(t, "import \"provider.mcl\" as lib\ninclude lib.ce^ll()\n")
	reply = serveReferenceSessionWithParams(t, params, openReferenceDocument(workspaceTestURI(main), 1, text), referenceQuery("doc", "hover", workspaceTestURI(main), pos.Line, pos.Character))["doc"]
	checkDocumentationHover(t, text, reply, "markdown", "lib.cell", "Required fields for $st", "`first` (`str`)", "`items`", "Optional fields for $st")

	partial, cursor := completionTestCursor(t, "import \"provider.mcl\" as lib\ninclude lib.ce^")
	reply = serveReferenceSessionWithParams(t, params, openReferenceDocument(workspaceTestURI(main), 1, partial), completionQuery("doc", workspaceTestURI(main), cursor))["doc"]
	item := needCompletionItem(t, completionTestItems(t, reply), "cell", completionClass)
	if item.Documentation == nil || !strings.Contains(item.Documentation.Value, "Required fields for $st") ||
		!strings.Contains(item.Documentation.Value, "Optional fields for $st") {
		t.Errorf("missing imported class completion contract: %+v", item.Documentation)
	}
}

func TestServeNativeDocumentationImportOrigin(t *testing.T) {
	root := t.TempDir()
	main := workspaceTestURI(filepath.Join(root, "main.mcl"))
	params := fmt.Sprintf(`{"rootUri":%q}`, workspaceTestURI(root))
	for _, module := range []string{"net/http", "project/http"} {
		dir := filepath.Join(root, module)
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
		writeWorkspaceSource(t, filepath.Join(dir, "main.mcl"), "func response() { \"project\" }\n")
	}

	text, cursor := completionTestCursor(t, `import "net/h^ttp" as web`)
	reply := serveReferenceSessionWithParams(t, params, openReferenceDocument(main, 1, text), referenceQuery("doc", "hover", main, cursor.Line, cursor.Character))["doc"]
	checkDocumentationHover(t, text, reply, "markdown", "net/http", "Stdlib module", "response")

	text, cursor = completionTestCursor(t, `import "project/h^ttp/" as web`)
	reply = serveReferenceSessionWithParams(t, params, openReferenceDocument(main, 1, text), referenceQuery("doc", "hover", main, cursor.Line, cursor.Character))["doc"]
	checkDocumentationHover(t, text, reply, "markdown", "project/http/", "Kind:** Module", "`response` (`function`)")

	text, cursor = completionTestCursor(t, "import \"project/http/\" as web\n$value = web.res^")
	reply = serveReferenceSessionWithParams(t, params, openReferenceDocument(main, 1, text), completionQuery("doc", main, cursor))["doc"]
	item := needCompletionItem(t, completionTestItems(t, reply), "response", completionFunction)
	if item.Documentation != nil {
		t.Errorf("project member got unrelated native documentation: %+v", item.Documentation)
	}
}

func TestServeNativeWorkspaceModuleCards(t *testing.T) {
	t.Setenv(mgmtModulePathEnv, "")
	root := t.TempDir()
	const directory = "fixtures😀/widget/"
	const importer = `import "fixtures😀/widget/" as chosen
import "file.mcl"
import "convert.mcl" as missing
import "convert"
`
	main := workspaceTestURI(putDiscoveryInput(t, root, "app.mcl", importer))
	metadata := putDiscoveryInput(t, root, directory+"metadata.yaml", "main: exports.mcl\n")
	putDiscoveryInput(t, root, directory+"main.mcl", "$fallback = false\n")
	entry := putDiscoveryInput(t, root, directory+"exports.mcl", `# SPDX-License-Identifier: GPL-3.0-only

# Public widget exports.
#
# For use in a deployment.

func render() { "widget" }
class component() {
	$hidden = "not exported"
}
$config = true
`)
	file := putDiscoveryInput(t, root, "file.mcl", "$value = true\n")
	alias := advancePosition(importer, 0, strings.Index(importer, "chosen")+2, position{})
	params := fmt.Sprintf(`{"rootUri":%q}`, workspaceTestURI(root))
	replies := serveReferenceSessionWithParams(t, params,
		referenceQuery("directory", "hover", main, 0, 10),
		referenceQuery("alias", "hover", main, alias.Line, alias.Character),
		referenceQuery("file", "hover", main, 1, 10),
		referenceQuery("missing", "hover", main, 2, 10),
		referenceQuery("missing-alias", "hover", main, 2, 25),
		referenceQuery("system", "hover", main, 3, 10),
	)
	want := []string{"```mcl\nimport \"" + directory + "\" as chosen\n```", "Public widget exports.\n\nFor use in a deployment.",
		"**Kind:** Module", "**Default namespace:** `widget`", "**Source:** `" + entry + "`",
		"**Symbols**\n\n- `component` (`class`)\n- `config` (`variable`)\n- `render` (`function`)"}
	h := checkDocumentationHover(t, importer, replies["directory"], "markdown", directory, want...)
	for _, excluded := range []string{"SPDX", "fallback", "hidden"} {
		if strings.Contains(h.Contents.Value, excluded) {
			t.Errorf("hover mentions %q: %s", excluded, h.Contents.Value)
		}
	}
	checkDocumentationHover(t, importer, replies["alias"], "markdown", "chosen", want...)
	checkDocumentationHover(t, importer, replies["file"], "markdown", "file.mcl", "**Default namespace:** `file`", file, "`value` (`variable`)")
	checkReferenceNull(t, replies["missing"])
	checkReferenceNull(t, replies["missing-alias"])
	checkDocumentationHover(t, importer, replies["system"], "markdown", "convert", "Stdlib module", "`format_bool` (`function`)")

	params = fmt.Sprintf(`{"rootUri":%q,"capabilities":{"textDocument":{"hover":{"contentFormat":["plaintext","markdown"]}}}}`, workspaceTestURI(root))
	draft := filepath.Join(root, directory, "draft.mcl")
	replies = serveReferenceSessionWithParams(t, params,
		openReferenceDocument(workspaceTestURI(metadata), 1, "main: draft.mcl\n"),
		openReferenceDocument(workspaceTestURI(draft), 1, "# Uses `draft` values.\n$buffer_value = true\n"),
		referenceQuery("draft", "hover", main, alias.Line, alias.Character),
	)
	h = checkDocumentationHover(t, importer, replies["draft"], "plaintext", "chosen",
		"import \""+directory+"\" as chosen\n\nUses draft values.", "Kind: Module", "Default namespace: widget",
		"Source: "+draft, "Symbols:\n- buffer_value (variable)")
	for _, excluded := range []string{"`", "**", "render", "exports.mcl"} {
		if strings.Contains(h.Contents.Value, excluded) {
			t.Errorf("plaintext overlay hover mentions %q: %s", excluded, h.Contents.Value)
		}
	}
}

func checkDocumentationHover(t *testing.T, text string, reply testReply, kind, span string, snippets ...string) hover {
	t.Helper()
	var h hover
	if err := json.Unmarshal(reply.Result, &h); err != nil || reply.Error != nil || h.Range == nil || h.Contents.Kind != kind {
		t.Fatalf("expected %s ranged hover, got %s (RPC error: %+v)", kind, reply.Result, reply.Error)
	}
	start, startOK := offsetAt(text, h.Range.Start)
	end, endOK := offsetAt(text, h.Range.End)
	if !startOK || !endOK || end < start || text[start:end] != span {
		t.Errorf("expected hover over %q, got %+v", span, h.Range)
	}
	for _, want := range snippets {
		if !strings.Contains(h.Contents.Value, want) {
			t.Errorf("hover %q is missing %q", h.Contents.Value, want)
		}
	}
	return h
}
