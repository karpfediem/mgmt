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

	"github.com/purpleidea/mgmt/lang/ast"
)

func TestServeCompletionGrammar(t *testing.T) {
	const uri = "untitled:GrammarCompletion"
	for _, tc := range []struct {
		name, text, label, insert string
		kind                     int
		absent                   []string
	}{
		{"keyword after an error", "@\nim^", "import", "import", completionKeyword, nil},
		{"type not a resource", "$x st^ = \"value\"", "str", "str", completionKeyword, []string{"state", "file"}},
		{"function declaration is not a call", "func prior_target() { 1 }\nfunc prior_^", "", "", 0, nil},
		{"namespaced resource kind", "collect remote:do^", "remote:done", "done", completionClass, nil},
		{"edge kind", "file \"somewhere\" {\n  Before => Fi^", "File", "File", completionClass, nil},
		{"resource edge key", "file \"somewhere\" {\n  Bef^", "Before", "Before", completionProperty, []string{"before"}},
		{"resource namespace key", "file \"somewhere\" {\n  Me^", "Meta:", "Meta:", completionModule, nil},
		{"resource namespace retains colon", `file "somewhere" { M^eta:hidden => true, }`, "Meta:", "Meta", completionModule, []string{"Meta"}},
		{"resource aggregate key", `file "somewhere" { Me^ta => struct{}, }`, "Meta", "Meta", completionProperty, []string{"Meta:"}},
		{"resource fields must type check and parse", `test "somewhere" { ^ }`, "int8", "int8", completionProperty, []string{"int", "bool", "str", "complex128"}},
		{"resource field", "file \"somewhere\" {\n  content => \"serial\",\n  ^", "state", "state", completionProperty, []string{"content", "import"}},
		{"value is not a field", "file \"somewhere\" {\n  state => ^", "true", "true", completionKeyword, []string{"state", "content"}},
		{"metaparam value is an expression", `file "somewhere" { Meta:hidden => ^`, "true", "true", completionKeyword, []string{"hidden", "Meta:", "state"}},
		{"lowercase meta is not a namespace", `file "somewhere" { meta:^`, "", "", 0, nil},
		{"capitalize only the namespace", `file "somewhere" { Meta:Hi^`, "", "", 0, nil},
		{"invalid resource namespace", `file "somewhere" { Before:^`, "", "", 0, nil},
		{"struct keys are not resource fields", `file "somewhere" { content => struct{ ^ }, }`, "", "", 0, nil},
		{"closed import string", `import "golang/str^ings"`, "golang/strings", "golang/strings", completionModule, nil},
		{"unclosed import string", `import "golang/str^`, "golang/strings", `golang/strings"`, completionModule, nil},
		{"ordinary string", `$subject = "golang/str^ings"`, "", "", 0, nil},
		{"comment", `# deliberately incomplete import "golang/str^`, "", "", 0, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text, pos := completionTestCursor(t, tc.text)
			reply := serveReferenceSession(t, openReferenceDocument(uri, 1, text), completionQuery("complete", uri, pos))["complete"]
			items := completionTestItems(t, reply)
			if tc.label == "" {
				if len(items) != 0 {
					t.Fatalf("expected no suggestions, got %+v", items)
				}
				return
			}
			item := needCompletionItem(t, items, tc.label, tc.kind)
			if item.TextEdit.NewText != tc.insert {
				t.Errorf("unexpected edit: %+v", item)
			}
			absentCompletions(t, items, tc.absent...)
		})
	}
}

func TestServeCompletionEditsUTF16WholeComponent(t *testing.T) {
	const uri = "untitled:WideCompletion"
	text, pos := completionTestCursor(t, `file "é😀" { sta^te => "exists", }`)
	reply := serveReferenceSession(t, openReferenceDocument(uri, 1, text), completionQuery("field", uri, pos))["field"]
	item := needCompletionItem(t, completionTestItems(t, reply), "state", completionProperty)
	want := textEdit{Range: sourceRange{Start: position{0, 13}, End: position{0, 18}}, NewText: "state"}
	if item.TextEdit != want || item.FilterText != "state" {
		t.Errorf("want %+v, got %+v", want, item)
	}
}

func TestServeCompletionResourceMeta(t *testing.T) {
	const uri = "untitled:ResourceMetaCompletion"
	query := func(marked string) []completionItem {
		t.Helper()
		text, pos := completionTestCursor(t, marked)
		reply := serveReferenceSession(t, openReferenceDocument(uri, 1, text), completionQuery("meta", uri, pos))["meta"]
		return completionTestItems(t, reply)
	}

	all := query(`file "x" { Meta:^`)
	schema := ast.ResourceMetaType()
	if len(all) != len(schema.Map) {
		t.Fatalf("want only the complete compiler metaparameter schema, got %+v", all)
	}
	for _, item := range all {
		want := schema.Map[item.Label]
		if want == nil || item.Kind != completionProperty || item.Detail != want.String() || item.TextEdit.NewText != item.Label {
			t.Errorf("not a supported metaparameter completion: %+v", item)
		}
	}
	needCompletionItem(t, all, "export", completionProperty)
	needCompletionItem(t, all, "timeout", completionProperty)

	// A complete property is still offered while replacing it; the colon,
	// neighboring whitespace, and the trailing portion of the line survive.
	items := query(`collect file "é😀" { Meta : hi^dden => true, }`)
	item := needCompletionItem(t, items, "hidden", completionProperty)
	want := textEdit{Range: sourceRange{Start: position{0, 28}, End: position{0, 34}}, NewText: "hidden"}
	if len(items) != 1 || item.FilterText != "hidden" || item.Detail != "bool" || item.TextEdit != want {
		t.Fatalf("unexpected collect meta completion: %+v; wanted edit %+v", items, want)
	}

	used := query("file \"x\" {\n  Meta:noop => true,\n  Meta:^\n  Meta:retry => 3,\n}")
	needCompletionItem(t, used, "hidden", completionProperty)
	absentCompletions(t, used, "noop", "retry", "state")
}

func TestServeCompletionLexicalScope(t *testing.T) {
	const uri = "untitled:ScopeCompletion"
	for _, tc := range []struct {
		name, text, label, detail string
		kind                     int
		absent                   []string
	}{
		{"inner binding hides outer binding", "$station int = 5\nif true {\n  $station str = \"inside\"\n  @\n  $signal = $st^", "$station", "str", completionVariable, nil},
		{"branch binding does not escape", "$outside = 1\nif true {\n  $secret = 2\n}\n$result = $^", "$outside", "variable", completionVariable, []string{"$secret"}},
		{"loop parameter", "for $ticker, $payload in [1, 2] {\n  $reading = $pa^", "$payload", "parameter", completionVariable, nil},
		{"typed function parameter", "func resolve($obsidian bool) bool {\n  $ob^", "$obsidian", "bool", completionVariable, nil},
		{"unfinished identifier", "$phase_shift = 1\n$result = $phase_^", "$phase_shift", "variable", completionVariable, nil},
		{"forward function declaration", "$result = astral_fo^rm()\nfunc astral_form() { 1 }", "astral_form", "function", completionFunction, nil},
		{"class include target", "class anchor {}\ninclude an^", "anchor", "class", completionClass, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text, pos := completionTestCursor(t, tc.text)
			reply := serveReferenceSession(t, openReferenceDocument(uri, 1, text), completionQuery("complete", uri, pos))["complete"]
			items := completionTestItems(t, reply)
			item := needCompletionItem(t, items, tc.label, tc.kind)
			if item.Detail != tc.detail {
				t.Errorf("want %q, got %+v", tc.detail, item)
			}
			if tc.kind == completionVariable && item.TextEdit.NewText != strings.TrimPrefix(tc.label, "$") {
				t.Errorf("completion should preserve the typed dollar: %+v", item)
			}
			absentCompletions(t, items, tc.absent...)
		})
	}
}

func TestServeCompletionFollowsUnsavedAliases(t *testing.T) {
	const uri = "untitled:AliasCompletion"
	old, oldPos := completionTestCursor(t, "import \"nonexistent_module/\"\nimport \"golang/strings\" as dispatch_table\nclass machinery {\n  $check = dispatch_table.has_pr^")
	stale, stalePos := completionTestCursor(t, "import \"golang/strings\" as morning_watch\n$check = dispatch_table.has_pr^")
	fresh, freshPos := completionTestCursor(t, "import \"golang/strings\" as morning_watch\n$check = morning_watch.has_pr^")
	shadow, shadowPos := completionTestCursor(t, "import \"golang/strings\" as dispatch_table\nclass machinery {\n  import \"fmt\" as dispatch_table\n  $check = dispatch_table.has_pr^")
	same, samePos := completionTestCursor(t, "import \"golang/strings\" as dispatch_table\nclass machinery {\n  import \"strings\" as dispatch_table\n  $check = dispatch_table.has_pr^")
	control, controlPos := completionTestCursor(t, "import \"golang/strings\" as dispatch_table\nclass machinery {\n  import \"fmt\" as dispatch_table\n  $check = dispatch_table.has_pre^fix(\"alpha\", \"al\")\n}\ninclude machinery\n")
	replies := serveReferenceSession(t,
		openReferenceDocument(uri, 1, old),
		completionQuery("old", uri, oldPos),
		changeReferenceDocument(uri, 2, stale),
		completionQuery("stale", uri, stalePos),
		changeReferenceDocument(uri, 1, old),
		completionQuery("ignored-version", uri, stalePos),
		changeReferenceDocument(uri, 3, fresh),
		completionQuery("fresh", uri, freshPos),
		changeReferenceDocument(uri, 4, shadow),
		completionQuery("shadow", uri, shadowPos),
		changeReferenceDocument(uri, 5, same),
		completionQuery("same", uri, samePos),
		changeReferenceDocument(uri, 6, control),
		referenceQuery("control", "hover", uri, controlPos.Line, controlPos.Character),
	)
	for _, id := range []string{"old", "fresh", "shadow"} {
		item := needCompletionItem(t, completionTestItems(t, replies[id]), "has_prefix", completionFunction)
		if item.FilterText != "has_prefix" || item.TextEdit.NewText != "has_prefix" || item.Detail != "golang/strings" {
			t.Errorf("incorrect alias member edit: %+v", item)
		}
	}
	for _, id := range []string{"stale", "ignored-version"} {
		absentCompletions(t, completionTestItems(t, replies[id]), "has_prefix")
	}
	item := needCompletionItem(t, completionTestItems(t, replies["same"]), "has_prefix", completionFunction)
	if item.Detail != "strings" || item.Documentation == nil || !strings.Contains(item.Documentation.Value, "**Module:** `strings`") {
		t.Errorf("same-name member should come from the nearer import: %+v", item)
	}
	checkDocumentationHover(t, control, replies["control"], "markdown", "has_prefix", "**Module:** `golang/strings`")
}

func TestServeCompletionWorkspaceExports(t *testing.T) {
	root := t.TempDir()
	entry := filepath.Join(root, "controller.mcl")
	library := filepath.Join(root, "manifold.mcl")
	if err := os.WriteFile(library, []byte("func obsolete_relay() { 0 }\n"), 0644); err != nil {
		t.Fatal(err)
	}
	uri, libraryURI := workspaceTestURI(entry), workspaceTestURI(library)
	fnText, fnPos := completionTestCursor(t, "import \"manifold.mcl\" as switchboard\n$result = switchboard.^")
	varText, varPos := completionTestCursor(t, "import \"manifold.mcl\" as switchboard\n$result = $switchboard.^")
	classText, classPos := completionTestCursor(t, "import \"manifold.mcl\" as switchboard\ninclude switchboard.^")
	pathText, pathPos := completionTestCursor(t, `import "mani^"`)
	replies := serveReferenceSessionWithParams(t, fmt.Sprintf(`{"rootUri":%q}`, workspaceTestURI(root)),
		openReferenceDocument(uri, 1, fnText),
		completionQuery("disk", uri, fnPos),
		openReferenceDocument(libraryURI, 1, "func current_relay() { 1 }\n$voltage = 5\nclass relay_group {}"),
		completionQuery("overlay", uri, fnPos),
		changeReferenceDocument(uri, 2, varText),
		completionQuery("variable", uri, varPos),
		changeReferenceDocument(uri, 3, classText),
		completionQuery("class", uri, classPos),
		changeReferenceDocument(uri, 4, pathText),
		completionQuery("path", uri, pathPos),
	)
	needCompletionItem(t, completionTestItems(t, replies["disk"]), "obsolete_relay", completionFunction)
	overlay := completionTestItems(t, replies["overlay"])
	needCompletionItem(t, overlay, "current_relay", completionFunction)
	absentCompletions(t, overlay, "obsolete_relay", "voltage", "relay_group")
	variables := completionTestItems(t, replies["variable"])
	needCompletionItem(t, variables, "voltage", completionVariable)
	absentCompletions(t, variables, "current_relay", "hostname")
	needCompletionItem(t, completionTestItems(t, replies["class"]), "relay_group", completionClass)
	needCompletionItem(t, completionTestItems(t, replies["path"]), "manifold.mcl", completionFile)
}

func completionTestCursor(t *testing.T, marked string) (string, position) {
	t.Helper()
	before, after, ok := strings.Cut(marked, "^")
	if !ok {
		t.Fatal("test source needs a cursor marker")
	}
	return before + after, advancePosition(before, 0, len(before), position{})
}

func completionQuery(id, uri string, cursor position) string {
	return referenceQuery(id, "completion", uri, cursor.Line, cursor.Character)
}

func completionTestItems(t *testing.T, reply testReply) []completionItem {
	t.Helper()
	var items []completionItem
	if err := json.Unmarshal(reply.Result, &items); err != nil || items == nil || reply.Error != nil {
		t.Fatalf("invalid completion response %s: %s (%v, %+v)", reply.ID, reply.Result, err, reply.Error)
	}
	return items
}

func needCompletionItem(t *testing.T, items []completionItem, label string, kind int) completionItem {
	t.Helper()
	var match completionItem
	for _, item := range items {
		if item.Label == label && item.Kind == kind {
			if match.Label != "" {
				t.Fatalf("duplicate %q completion: %+v", label, items)
			}
			match = item
		}
	}
	if match.Label == "" {
		t.Fatalf("missing %q completion of kind %d in %+v", label, kind, items)
	}
	return match
}

func absentCompletions(t *testing.T, items []completionItem, labels ...string) {
	t.Helper()
	for _, item := range items {
		for _, label := range labels {
			if item.Label == label {
				t.Errorf("unexpected completion: %+v", item)
			}
		}
	}
}
