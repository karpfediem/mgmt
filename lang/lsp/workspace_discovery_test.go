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
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func putDiscoveryInput(t *testing.T, root, name, text string) string {
	t.Helper()
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func assertDiscoveryEntries(t *testing.T, got []string, want ...string) {
	t.Helper()
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("entries = %v, want %v", got, want)
	}
}

func TestWorkspaceDiscoveryTransitivePrograms(t *testing.T) {
	root := t.TempDir()
	target := putDiscoveryInput(t, root, "package/public/exports.mcl", "$shared = 42\n")
	metadata := putDiscoveryInput(t, root, "package/metadata.yaml", "main: private/bridge.mcl\n")
	bridge := putDiscoveryInput(t, root, "package/private/bridge.mcl", "import \"../public/exports.mcl\" as exported\n$value = $exported.shared\n")
	caller := putDiscoveryInput(t, root, "programs/first/run.mcl", "import \"../../package/\" as pkg\n$value = $pkg.value\n")
	independent := putDiscoveryInput(t, root, "programs/other/not-main.mcl", "import \"../../package/public/exports.mcl\" as exported\n$value = $exported.shared\n")
	nested := putDiscoveryInput(t, root, "programs/nested.mcl", "class example {\n\timport \"../package/\" as pkg\n\t$value = $pkg.value\n}\ninclude example\n")
	putDiscoveryInput(t, root, "other/exports.mcl", "$shared = 20\n")
	putDiscoveryInput(t, root, "other/program.mcl", "import \"exports.mcl\" as exported\n$value = $exported.shared\n")
	putDiscoveryInput(t, root, "comment.mcl", "# import \"package/public/exports.mcl\" as exported\n$value = 1\n")
	putDiscoveryInput(t, root, "broken.mcl", "import \"package/public/exports.mcl\" as exported\n$value =\n")

	var index workspaceIndex
	got := index.candidates(t.Context(), []string{root}, "", nil, nil, target)
	if got == nil {
		t.Fatal("workspace not discovered")
	}
	assertDiscoveryEntries(t, got.entries, target, metadata, bridge, caller, independent, nested)
	assertDiscoveryEntries(t, got.entriesFor(bridge), bridge, metadata, caller, nested)
}

func TestWorkspaceDiscoveryClosedEditsAndNewOverlays(t *testing.T) {
	root := t.TempDir()
	other := putDiscoveryInput(t, root, "other.mcl", "$named = 2\n")
	target := filepath.Join(root, "new", "nested", "exports.mcl")
	metadata := filepath.Join(root, "new", "metadata.yaml")
	first := putDiscoveryInput(t, root, "saved.mcl", "import \"other.mcl\" as a\n$value = $a.named\n")
	second := filepath.Join(root, "unsaved.mcl")
	overlay := map[string]string{
		target:   "$named = 1\n",
		metadata: "main: nested/exports.mcl\n",
		first:    "import \"new/\" as a\n$value = $a.named\n",
		second:   "import \"new/nested/exports.mcl\" as a\n$value = $a.named\n",
	}

	var index workspaceIndex
	got := index.candidates(t.Context(), []string{root}, "", overlay, nil, target)
	assertDiscoveryEntries(t, got.entries, target, metadata, first, second)
	assertDiscoveryEntries(t, got.entriesFor(other), other)
	if got.sources[first] != overlay[first] || got.sources[target] != overlay[target] || got.sources[metadata] != overlay[metadata] {
		t.Fatalf("snapshot did not use overlays: %v", got.sources)
	}

	// Closing the importer exposes disk, and later closed edits must change
	// the graph without an LSP notification. Earlier snapshots stay intact.
	delete(overlay, first)
	closed := index.candidates(t.Context(), []string{root}, "", overlay, nil, target)
	assertDiscoveryEntries(t, closed.entries, target, metadata, second)
	assertDiscoveryEntries(t, closed.entriesFor(other), other, first)
	putDiscoveryInput(t, root, "saved.mcl", "import \"new/\" as a\n$value = $a.named\n")
	fresh := index.candidates(t.Context(), []string{root}, "", overlay, nil, target)
	assertDiscoveryEntries(t, fresh.entries, target, metadata, first, second)
	assertDiscoveryEntries(t, closed.entries, target, metadata, second)
}

func TestWorkspaceDiscoveryMetadataAncestry(t *testing.T) {
	root := t.TempDir()
	metadata := putDiscoveryInput(t, root, "metadata.yaml", "main: app.mcl\npath: deps/\n")
	app := putDiscoveryInput(t, root, "app.mcl", "import \"child/\" as lib\n$value = $lib.value\n")
	child := putDiscoveryInput(t, root, "child/metadata.yaml", "main: code.mcl\n")
	childCode := putDiscoveryInput(t, root, "child/code.mcl", "import \"git://example.com/tool\" as tool\n$value = $tool.id\n")
	localModule := putDiscoveryInput(t, root, "deps/example.com/tool/metadata.yaml", "main: entry.mcl\n")
	target := putDiscoveryInput(t, root, "deps/example.com/tool/entry.mcl", "$id = 1\n")
	globalMetadata := putDiscoveryInput(t, root, "modules/example.com/tool/metadata.yaml", "main: entry.mcl\n")
	global := putDiscoveryInput(t, root, "modules/example.com/tool/entry.mcl", "$id = 2\n")

	var index workspaceIndex
	got := index.candidates(t.Context(), []string{root}, "", nil, nil, target)
	assertDiscoveryEntries(t, got.entries, target, localModule, metadata)
	assertDiscoveryEntries(t, got.entriesFor(global), app, child, childCode)
	got = index.candidates(t.Context(), []string{root}, "", nil, nil, global)
	assertDiscoveryEntries(t, got.entries, app, child, childCode, global, globalMetadata)
}

func TestWorkspaceDiscoveryLimits(t *testing.T) {
	root := t.TempDir()
	target := putDiscoveryInput(t, root, "dep.mcl", "$value = 1\n")
	caller := putDiscoveryInput(t, root, "caller.mcl", "import \"dep.mcl\" as dep\n$value = $dep.value\n")
	large := putDiscoveryInput(t, root, "large.mcl", "")
	if err := os.Truncate(large, workspaceMaxSourceSize+1); err != nil {
		t.Fatal(err)
	}

	var index workspaceIndex
	got := index.candidates(t.Context(), []string{root}, "", nil, nil, target)
	if got.incomplete {
		t.Fatal("an oversized unrelated file truncated an otherwise valid query")
	}
	assertDiscoveryEntries(t, got.entries, target, caller)
	if !index.candidates(t.Context(), []string{root}, "", nil, nil, large).incomplete {
		t.Fatal("an oversized query source must not look like a complete answer")
	}

	fd, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer fd.Close()
	inputs := index.inputs(t.Context(), "", fd, nil, nil)
	inputs.walk(2)
	if !inputs.incomplete {
		t.Fatal("exhausted directory inventory must not look complete")
	}
}

func TestWorkspaceInputBoundaries(t *testing.T) {
	root := t.TempDir()
	saved := putDiscoveryInput(t, root, "nested/saved.mcl", "$value = 1\n")
	open := filepath.Join(root, "nested", "open.mcl")
	overlay := map[string]string{open: "$value = 2\n"}
	separator := string(filepath.Separator)
	fd, err := os.OpenRoot(root + separator)
	if err != nil {
		t.Fatal(err)
	}
	defer fd.Close()

	var index workspaceIndex
	disk := index.inputs(t.Context(), "", fd, overlay, nil)
	if file := disk.read(saved); file == nil || file.text != "$value = 1\n" {
		t.Fatalf("trailing separator hid a saved input: %+v", file)
	}
	if file := disk.read(open); file == nil || file.text != overlay[open] {
		t.Fatalf("trailing separator hid an open input: %+v", file)
	}
	escape := root + separator + ".." + separator + "other.mcl"
	if workspacePathWithin(root+separator, escape) || workspacePathWithin(root+separator, root) {
		t.Fatal("strict containment should reject a traversal and the root itself")
	}

	virtual := index.inputs(t.Context(), filepath.VolumeName(root)+separator, nil, overlay, nil)
	if file := virtual.read(open); file == nil || file.text != overlay[open] || virtual.read(saved) != nil {
		t.Fatalf("virtual volume root should see editor buffers but not disk: %+v", file)
	}
	if none := index.inputs(t.Context(), "", nil, overlay, nil); none.read(open) != nil {
		t.Fatal("an absent root must not act as the filesystem root")
	}
}

func TestWorkspaceDiscoveryConfinesInputs(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	target := putDiscoveryInput(t, root, "local/main.mcl", "$shared = 42\n")
	pub := putDiscoveryInput(t, root, "closed.mcl", "import \"local/main.mcl\" as module\n$value = $module.shared\n")
	putDiscoveryInput(t, root, "through-link.mcl", "import \"link/main.mcl\" as module\n$value = $module.shared\n")
	putDiscoveryInput(t, root, "directory.mcl", "import \"local/\" as module\n$value = $module.shared\n")
	putDiscoveryInput(t, root, ".git/importer.mcl", "import \"../local/main.mcl\" as module\n$value = $module.shared\n")
	outsideFile := putDiscoveryInput(t, outside, "back.mcl", "$shared = 7\n")
	putDiscoveryInput(t, root, "outside.mcl", "import \"outside-link.mcl\" as module\n$value = $module.shared\n")
	for name, path := range map[string]string{
		"link":                filepath.Dir(target),
		"alias.mcl":           pub,
		"outside-link.mcl":    outsideFile,
		"local/metadata.yaml": outsideFile,
	} {
		if err := os.Symlink(path, filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}

	var index workspaceIndex
	got := index.candidates(t.Context(), []string{root}, "", nil, nil, target)
	assertDiscoveryEntries(t, got.entries, target, pub)
	if !got.blocked[filepath.Join(root, "local/metadata.yaml")] {
		t.Fatal("unsafe metadata must block the directory's default main")
	}
	for _, name := range []string{outsideFile, filepath.Join(root, "outside-link.mcl"), filepath.Join(root, "alias.mcl"), filepath.Join(root, "link/main.mcl")} {
		if _, ok := got.sources[name]; ok {
			t.Errorf("unexpected aliased source %q", name)
		}
	}
	if index.candidates(t.Context(), []string{string(filepath.Separator)}, "", nil, nil, target) != nil {
		t.Fatal("volume-root discovery should be disabled")
	}

	conflict := index.candidates(t.Context(), []string{root}, "", nil, map[string]bool{target: true}, target)
	assertDiscoveryEntries(t, conflict.entries)
	if !conflict.blocked[target] {
		t.Fatal("ambiguous open source must not fall through to its saved copy")
	}
}
