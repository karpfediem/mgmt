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
	providerURI := workspaceTestURI(provider)
	replies := serveReferenceSessionWithParams(t, params,
		referenceQuery("class", "hover", providerURI, 0, len("class cell")),
		referenceQuery("parameter", "hover", providerURI, pos.Line, pos.Character))
	h := checkDocumentationHover(t, text, replies["class"], "markdown", "cell",
		"```mcl\nclass cell($st)\n```", "**Kind:** Class", fmt.Sprintf("**Source:** `%s:1`", provider),
		"**Required fields for $st**\n\n- `first` (`str`)\n- `items`\n- `other` (`str`)",
		"**Optional fields for $st**\n\n- `active` (`bool`)")
	if strings.Contains(h.Contents.Value, "Include contract") {
		t.Errorf("class declaration labeled as an include: %s", h.Contents.Value)
	}
	checkDocumentationHover(t, text, replies["parameter"], "markdown", "$st", "Class parameter",
		"**Required fields**\n\n- `first` (`str`)\n- `items`\n- `other` (`str`)",
		"**Optional fields**\n\n- `active` (`bool`)")

	text, pos = completionTestCursor(t, "import \"provider.mcl\" as lib\ninclude lib.ce^ll(struct{first => \"demo\", active => true})\n")
	writeWorkspaceSource(t, main, text)
	reply := serveReferenceSessionWithParams(t, params, referenceQuery("doc", "hover", workspaceTestURI(main), pos.Line, pos.Character))["doc"]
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

func TestServeNativeDocumentationRemoteClass(t *testing.T) {
	root, modules := t.TempDir(), t.TempDir()
	t.Setenv(mgmtModulePathEnv, modules)
	readModule := func(module string) string {
		t.Helper()
		source, err := os.ReadFile(filepath.Join("..", "..", "modules", module, "main.mcl"))
		if err != nil {
			t.Fatal(err)
		}
		return string(source)
	}

	// Use the shipped declarations and include rather than inferring a
	// signature from the include's string argument.
	const repository = "https://github.com/purpleidea/mgmt"
	const relative = "github.com/purpleidea/mgmt/modules/misc"
	digest := sha256.Sum256([]byte(repository + "\x00" + relative))
	cache := filepath.Join(modules, ".mgmt", "downloads", fmt.Sprintf("%x", digest))
	target := filepath.Join(cache, "modules", "misc")
	const leaf = "https://example.test/team/leaf"
	miscSource := readModule("misc")
	source := "import \"" + leaf + "\" as leaf\n" + miscSource
	provider := putDiscoveryInput(t, target, "entry.mcl", source)
	putDiscoveryInput(t, target, "metadata.yaml", "main: entry.mcl\n")
	stage := filepath.Join(modules, relative)
	publishTestCheckoutLink(t, stage, target, map[string]any{
		"version": 2, "targetDirectory": target, "role": "downloaded", "repository": repository,
	})
	selected := filepath.Join(root, "selected")
	putDiscoveryInput(t, selected, "metadata.yaml", "main: entry.mcl\n")
	putDiscoveryInput(t, selected, "entry.mcl", "$available = true\n")
	publishTestCheckoutLink(t, filepath.Join(modules, "example.test/team/leaf"), selected, map[string]any{
		"version": 2, "targetDirectory": selected, "role": "local", "workspace": root,
	})

	// The importer has an unrelated error, and the include is inside an
	// uninstantiated class. Lookup must intentionally scope just this import.
	importer := "import \"unavailable.mcl\"\n" + readModule("etcd")
	const name = "misc.systemd_daemon_reload"
	start := strings.Index(importer, "include "+name+"(\"systemctl daemon-reload\")")
	decl := strings.Index(source, "class systemd_daemon_reload($name)")
	if start < 0 || decl < 0 {
		t.Fatal("the shipped systemd_daemon_reload example changed")
	}
	pos := advancePosition(importer, 0, start+len("include "+name), position{})
	line := advancePosition(source, 0, decl, position{}).Line + 1
	main := workspaceTestURI(filepath.Join(root, "main.mcl"))
	params := fmt.Sprintf(`{"rootUri":%q}`, workspaceTestURI(root))
	query := func() testReply {
		return serveReferenceSessionWithParams(t, params, openReferenceDocument(main, 1, importer),
			referenceQuery("doc", "hover", main, pos.Line, pos.Character))["doc"]
	}
	checkClass := func(provider string, line int) {
		t.Helper()
		checkDocumentationHover(t, importer, query(), "markdown", name,
			"```mcl\nclass misc.systemd_daemon_reload($name)\n```",
			"systemd_daemon_reload creates an exec which runs a systemctl daemon-reload if\none is needed.",
			"attach an edge to it.\nTODO: can we use: systemctl show foo.service --property=NeedDaemonReload",
			fmt.Sprintf("**Source:** `%s:%d`", provider, line))
	}
	checkClass(provider, line)

	if err := os.Remove(filepath.Join(checkoutStateDirectory(stage), checkoutStateFile)); err != nil {
		t.Fatal(err)
	}
	checkReferenceNull(t, query())

	// A conventional staged module is authorized without checkout-link
	// metadata and must document its own declaration path.
	if err := os.Remove(stage); err != nil {
		t.Fatal(err)
	}
	putDiscoveryInput(t, stage, "metadata.yaml", "main: main.mcl\n")
	provider = putDiscoveryInput(t, stage, "main.mcl", miscSource)
	checkClass(provider, line-1)
}

func TestServeNativeDocumentationClassSignatures(t *testing.T) {
	root := t.TempDir()
	t.Setenv(mgmtModulePathEnv, "")
	path := filepath.Join(root, "main.mcl")
	main := workspaceTestURI(path)
	provider := putDiscoveryInput(t, root, "provider.mcl", `# Provider handles a value.
#
# The second parameter is optional in the caller's data model.
class widget(
	$value,
	$opts map{str: int},
) {}
`)
	params := fmt.Sprintf(`{"rootUri":%q}`, workspaceTestURI(root))
	for _, tc := range []struct {
		name, source, span, signature, declaration, prose, kind string
	}{
		{"local without parentheses", "# Detached description.\n\nclass empty {}\ninclude em^pty\n", "empty",
			"class empty", path + ":3", "", "Class"},
		{"local explicit empty parameters", "class empty() {}\ninclude em^pty()\n", "empty",
			"class empty()", path + ":1", "", "Class"},
		{"local untyped argument", "# Keeps the written name.\nclass item($name) {\n  print $name {}\n}\ninclude it^em(\"text\")\n", "item",
			"class item($name)", path + ":2", "Keeps the written name.", "Class"},
		{"forward local include", "include la^ter(\"text\")\n# Declared below its use.\nclass later($name) {}\n", "later",
			"class later($name)", path + ":3", "Declared below its use.", "Class"},
		{"imported alias and multiple arguments", "import \"provider.mcl\" as chosen\ninclude cho^sen . widget(\"text\", {})\n", "chosen . widget",
			"class chosen.widget(\n\t$value,\n\t$opts map{str: int},\n)", provider + ":4",
			"Provider handles a value.\n\nThe second parameter is optional in the caller's data model.", "Class"},
		{"bundled class", "import \"example\" as chosen\ninclude chosen.te^st1\n", "chosen.test1",
			"class chosen.test1", "lang/core/example/test1.mcl:39", "This is a native (mcl) class.", "Stdlib class"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text, pos := completionTestCursor(t, tc.source)
			reply := serveReferenceSessionWithParams(t, params, openReferenceDocument(main, 1, text),
				referenceQuery("doc", "hover", main, pos.Line, pos.Character))["doc"]
			want := []string{"```mcl\n" + tc.signature + "\n```", tc.declaration, "**Kind:** " + tc.kind}
			if tc.prose != "" {
				want = append(want, tc.prose)
			}
			h := checkDocumentationHover(t, text, reply, "markdown", tc.span, want...)
			if strings.Contains(h.Contents.Value, "Detached description") || strings.Contains(h.Contents.Value, "inferred fields") {
				t.Errorf("hover contains unrelated text: %s", h.Contents.Value)
			}
		})
	}
}

func TestServeNativeDocumentationClassExample(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "examples", "lang", "class-include.mcl"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	path := filepath.Join(t.TempDir(), "class-include.mcl")
	uri := workspaceTestURI(path)
	queries := []string{openReferenceDocument(uri, 1, text)}
	cases := []struct {
		line, declaration   int
		prefix, name, params string
	}{
		{2, 2, "class ", "foo", ""},
		{12, 12, "class ", "bar", "($a, $b)"},
		{20, 2, "include ", "foo", ""},
		{21, 2, "include ", "foo", ""},
		{22, 12, "include ", "bar", "($a, $b)"},
		{23, 12, "include ", "bar", "($a, $b)"},
		{24, 12, "include ", "bar", "($a, $b)"},
	}
	for _, tc := range cases {
		queries = append(queries, referenceQuery(fmt.Sprint(tc.line), "hover", uri, tc.line-1, len(tc.prefix+tc.name)))
	}
	replies := serveReferenceSession(t, queries...)
	for _, tc := range cases {
		t.Run(fmt.Sprint(tc.line), func(t *testing.T) {
			want := []string{"```mcl\nclass " + tc.name + tc.params + "\n```", "**Kind:** Class", fmt.Sprintf("**Source:** `%s:%d`", path, tc.declaration)}
			if tc.name == "bar" {
				want = append(want, "a parameterized class")
			}
			h := checkDocumentationHover(t, text, replies[fmt.Sprint(tc.line)], "markdown", tc.name, want...)
			at := sourceRange{
				Start: position{tc.line - 1, len(tc.prefix)},
				End:   position{tc.line - 1, len(tc.prefix + tc.name)},
			}
			if *h.Range != at {
				t.Errorf("hover returned %+v instead of the selected occurrence %+v", *h.Range, at)
			}
			for _, body := range []string{"duplicate", "inside foo", "inside bar"} {
				if strings.Contains(h.Contents.Value, body) {
					t.Errorf("hover borrowed a body or call-site comment: %s", h.Contents.Value)
				}
			}
		})
	}
}

func TestServeNativeDocumentationClassDeclarationOverlay(t *testing.T) {
	root := t.TempDir()
	path := putDiscoveryInput(t, root, "main.mcl", `class widget($saved str) {}
class component {
  class widget($old bool) {}
}
`)
	const edited = `# The outer widget.
class widget($outer str) {}
class component {
  # The nested widget, from the unsaved buffer.
  class widget($inner int, $flag) { # The preceding comment is more descriptive.
  }
  include widget(42, true)
}
`
	uri := workspaceTestURI(path)
	params := fmt.Sprintf(`{"rootUri":%q}`, workspaceTestURI(root))
	replies := serveReferenceSessionWithParams(t, params,
		openReferenceDocument(uri, 1, "class widget($saved str) {}\n"),
		changeReferenceDocument(uri, 2, edited),
		referenceQuery("outer", "hover", uri, 1, len("class wid")),
		referenceQuery("nested", "hover", uri, 4, len("  class wid")),
		referenceQuery("include", "hover", uri, 6, len("  include wid")))
	checkDocumentationHover(t, edited, replies["outer"], "markdown", "widget", "class widget($outer str)", "The outer widget.", path+":2")
	for _, target := range []string{"nested", "include"} {
		h := checkDocumentationHover(t, edited, replies[target], "markdown", "widget",
			"class widget($inner int, $flag)", "The nested widget, from the unsaved buffer.", path+":5")
		if strings.Contains(h.Contents.Value, "The preceding comment is more descriptive.") {
			t.Errorf("hover used the inline comment instead of the preceding comment: %s", h.Contents.Value)
		}
	}

	const untitled = "untitled:ClassDocumentation"
	text, pos := completionTestCursor(t, "# No file has been saved yet.\nclass dra^ft() {}\n")
	reply := serveReferenceSession(t, openReferenceDocument(untitled, 1, text),
		referenceQuery("draft", "hover", untitled, pos.Line, pos.Character))["draft"]
	checkDocumentationHover(t, text, reply, "markdown", "draft", "class draft()", "No file has been saved yet.", untitled+":2")
}

func TestServeNativeDocumentationClassScope(t *testing.T) {
	root := t.TempDir()
	t.Setenv(mgmtModulePathEnv, "")
	main := workspaceTestURI(filepath.Join(root, "main.mcl"))
	outer := putDiscoveryInput(t, root, "outer.mcl", "# Outer widget.\nclass widget($outer) {}\n")
	inner := putDiscoveryInput(t, root, "inner.mcl", "# Inner widget.\nclass widget($inner) {}\n")
	putDiscoveryInput(t, root, "unrelated.mcl", "class different {}\n")
	params := fmt.Sprintf(`{"rootUri":%q}`, workspaceTestURI(root))
	for _, tc := range []struct {
		name, inner, decl, signature, prose string
	}{
		{"inner alias wins", `import "inner.mcl" as chosen`, inner, "class chosen.widget($inner)", "Inner widget."},
		{"resolved import without member", `import "unrelated.mcl" as chosen`, outer, "class chosen.widget($outer)", "Outer widget."},
		{"unresolved import may shadow", `import "missing.mcl" as chosen`, "", "", ""},
		{"duplicate alias", "import \"unrelated.mcl\" as chosen\nimport \"inner.mcl\" as chosen", "", "", ""},
		{"unscoped include alias", "class wrapper {}\ninclude wrapper as chosen", "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text, pos := completionTestCursor(t, "import \"outer.mcl\" as chosen\nclass caller {\n"+tc.inner+"\ninclude chosen.wid^get()\n}\n")
			reply := serveReferenceSessionWithParams(t, params, openReferenceDocument(main, 1, text),
				referenceQuery("doc", "hover", main, pos.Line, pos.Character))["doc"]
			if tc.decl == "" {
				checkReferenceNull(t, reply)
				return
			}
			checkDocumentationHover(t, text, reply, "markdown", "chosen.widget",
				"```mcl\n"+tc.signature+"\n```", tc.prose, tc.decl+":2")
		})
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
