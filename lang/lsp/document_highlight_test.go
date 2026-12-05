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
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestServeDocumentHighlightUnsavedShadowing(t *testing.T) {
	const uri = "file:///highlights/main.mcl"
	const text = `$x = "outer"
if true == func($x str) { "🦊 ${x}" == $x }("inner") {}
print ["🦊 ${x}", $x] {}
`
	edited := strings.Replace(text, `print ["🦊`, "# unsaved $x\n"+`print ["🦊🦊`, 1)
	replies := serveReferenceSession(t,
		openReferenceDocument(uri, 1, text),
		referenceQuery("outer", "documentHighlight", uri, 0, 0),
		referenceQuery("inner", "documentHighlight", uri, 1, 39),
		referenceQuery("surrogate", "documentHighlight", uri, 1, 28),
		changeReferenceDocument(uri, 2, edited),
		referenceQuery("edited", "documentHighlight", uri, 3, 21),
		referenceQuery("comment", "documentHighlight", uri, 2, 11),
	)
	checkDocumentHighlights(t, replies["outer"], highlightAt(0, 1, 2, 3), highlightAt(2, 13, 14, 2), highlightAt(2, 18, 20, 2))
	checkDocumentHighlights(t, replies["inner"], highlightAt(1, 17, 18, 3), highlightAt(1, 32, 33, 2), highlightAt(1, 39, 41, 2))
	checkDocumentHighlights(t, replies["edited"], highlightAt(0, 1, 2, 3), highlightAt(3, 15, 16, 2), highlightAt(3, 20, 22, 2))
	checkDocumentHighlights(t, replies["surrogate"])
	checkDocumentHighlights(t, replies["comment"])
}

func TestServeDocumentHighlightQualifiedBindings(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "main.mcl")
	uri := workspaceTestURI(file)
	const text = `import "dep.mcl" as dep
import "other.mcl" as other
import "fmt" as format
print ["é😀", $dep.value, $other.value, $dep . spare, $dep.value] {}
print [format . printf("x"), format.printf("y")] {}
if true {
	import "inner.mcl" as dep
	print $dep.value {}
}
`
	writeWorkspaceSource(t, file, text)
	writeWorkspaceSource(t, filepath.Join(root, "dep.mcl"), "$value = \"dep\"\n$spare = \"spare\"\n")
	writeWorkspaceSource(t, filepath.Join(root, "other.mcl"), "$value = \"other\"\n")
	writeWorkspaceSource(t, filepath.Join(root, "inner.mcl"), "$value = \"inner\"\n")
	params := fmt.Sprintf(`{"rootUri":%q}`, workspaceTestURI(root))
	replies := serveReferenceSessionWithParams(t, params,
		referenceQuery("dep-member", "documentHighlight", uri, 3, 20),
		referenceQuery("other-member", "documentHighlight", uri, 3, 34),
		referenceQuery("dep-alias", "documentHighlight", uri, 0, 21),
		referenceQuery("dep-qualifier", "documentHighlight", uri, 3, 44), // Caret at the end of the alias.
		referenceQuery("inner-qualifier", "documentHighlight", uri, 7, 9),
		referenceQuery("builtin-member", "documentHighlight", uri, 4, 17),
		referenceQuery("builtin-alias", "documentHighlight", uri, 4, 33),
		referenceQuery("declaration", "documentHighlight", workspaceTestURI(filepath.Join(root, "dep.mcl")), 0, 1),
	)
	checkDocumentHighlights(t, replies["dep-member"], highlightAt(3, 19, 24, 2), highlightAt(3, 59, 64, 2))
	checkDocumentHighlights(t, replies["other-member"], highlightAt(3, 33, 38, 2))
	depNamespace := []documentHighlight{highlightAt(0, 20, 23, 3), highlightAt(3, 15, 18, 2), highlightAt(3, 41, 44, 2), highlightAt(3, 55, 58, 2)}
	checkDocumentHighlights(t, replies["dep-alias"], depNamespace...)
	checkDocumentHighlights(t, replies["dep-qualifier"], depNamespace...)
	checkDocumentHighlights(t, replies["inner-qualifier"], highlightAt(6, 23, 26, 3), highlightAt(7, 8, 11, 2))
	checkDocumentHighlights(t, replies["builtin-member"], highlightAt(4, 16, 22, 2), highlightAt(4, 36, 42, 2))
	checkDocumentHighlights(t, replies["builtin-alias"], highlightAt(2, 16, 22, 3), highlightAt(4, 7, 13, 2), highlightAt(4, 29, 35, 2))
	checkDocumentHighlights(t, replies["declaration"], highlightAt(0, 1, 6, 3))
}

func highlightAt(line, start, end, kind int) documentHighlight {
	return documentHighlight{sourceRange{Start: position{line, start}, End: position{line, end}}, kind}
}

func checkDocumentHighlights(t *testing.T, reply testReply, want ...documentHighlight) {
	t.Helper()
	var got []documentHighlight
	if err := json.Unmarshal(reply.Result, &got); err != nil || got == nil || reply.Error != nil || !slices.Equal(got, want) {
		t.Errorf("highlights %s: want %+v, got %s (RPC error: %+v)", reply.ID, want, reply.Result, reply.Error)
	}
}
