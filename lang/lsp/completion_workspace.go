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
	"context"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"

	"github.com/purpleidea/mgmt/lang/analysis"
	"github.com/purpleidea/mgmt/lang/core"
	"github.com/purpleidea/mgmt/lang/funcs"
	"github.com/purpleidea/mgmt/lang/interfaces"
	langUtil "github.com/purpleidea/mgmt/lang/util"
)

type completionWorkspace struct {
	ctx    context.Context
	server *server
	entry  string
	graph  *workspaceGraph
	opened bool
}

// Completion follows its own imports, not the workspace reverse-reference
// inventory. In particular, a missing unrelated module need not be found or
// even probed when completing one qualified name.
func (w *completionWorkspace) open() bool {
	if w.opened {
		return w.graph != nil
	}
	w.opened = true
	root := openDiscoveryRoot(w.server.roots, w.entry)
	if root == nil {
		return false
	}
	snapshot := w.server.snapshot()
	w.graph = &workspaceGraph{
		workspaceInputs: &workspaceInputs{
			ctx:       w.ctx,
			root:      root,
			overlay:   snapshot.files,
			ambiguous: snapshot.ambiguous,
			saved:     make(map[string]workspaceSavedInput),
			open:      make(map[string]*workspaceSyntax),
			stats:     make(map[string]workspacePathInfo),
			parsed:    make(map[string]*workspaceSyntax),
			sources:   make(map[string]string),
			blocked:   make(map[string]bool),
			oversized: make(map[string]bool),
			remaining: workspaceMaxSourceBytes,
		},
		modules: filepath.Join(root.Name(), interfaces.ModuleDirectory) + string(filepath.Separator),
		states:  make(map[workspaceProgramKey]*workspaceProgram),
		active:  make(map[string]bool),
		byFile:  make(map[string][]*workspaceProgram),
	}
	return true
}

func (w *completionWorkspace) close() {
	if w.graph != nil {
		w.graph.root.Close()
	}
}

func (w *completionWorkspace) importScope(imp *interfaces.ImportData) (variables, functions, classes []string) {
	const untitled = "/untitled.mcl"
	// Native modules can be completed in untitled documents and never touch
	// the filesystem, even if a workspace is open.
	if imp.IsSystem {
		return analysis.NewWorkspaceSnapshot("/", nil, nil).CompletionImportScope(w.ctx, untitled, "", imp.Name)
	}
	if w.entry == "" {
		return nil, nil, nil
	}
	if !w.open() {
		snapshot := w.server.snapshot()
		metadataPath, _ := w.metadata("/", func(name string) *interfaces.Metadata {
			if text, open := snapshot.files[name]; open {
				metadata, _ := interfaces.ParseMetadata(strings.NewReader(text))
				return metadata
			}
			return nil
		})
		return analysis.NewWorkspaceSnapshot("/", snapshot.files, snapshot.ambiguous).CompletionImportScope(w.ctx, w.entry, metadataPath, imp.Name)
	}
	g := w.graph
	root := g.root.Name()
	metadataPath, metadata := w.metadata(root, func(name string) *interfaces.Metadata {
		if source := g.read(name); source != nil {
			return source.metadata
		}
		return nil
	})
	base := filepath.Dir(w.entry) + string(filepath.Separator)
	parent := &g.plain
	if metadataPath != "" {
		base = filepath.Dir(metadataPath) + string(filepath.Separator)
		parent = metadata
		// ParseFileInput also reads the edited main; it is not parsed or
		// compiled by CompletionImportScope.
		g.read(w.entry)
	}
	if filename := g.importInput(base, metadata, imp); filename != "" {
		g.visit(filename, parent, 0)
	}
	return analysis.NewWorkspaceSnapshot(root, g.sources, g.blocked).CompletionImportScope(w.ctx, w.entry, metadataPath, imp.Name)
}

func (w *completionWorkspace) metadata(root string, read func(string) *interfaces.Metadata) (string, *interfaces.Metadata) {
	for dir := filepath.Dir(w.entry); ; dir = filepath.Dir(dir) {
		name := filepath.Join(dir, interfaces.MetadataFilename)
		if metadata := read(name); metadata != nil && filepath.Join(dir, metadata.Main) == w.entry {
			copy := *metadata
			if copy.SetAbsSelfPath(dir+string(filepath.Separator)) == nil {
				return name, &copy
			}
		}
		if dir == root || filepath.Dir(dir) == dir {
			return "", &interfaces.Metadata{Main: filepath.Base(w.entry)}
		}
	}
}

var completionSystemModules = sync.OnceValue(func() map[string]bool {
	modules := make(map[string]bool)
	add := func(name string) {
		if i := strings.LastIndex(name, interfaces.ModuleSep); i > 0 {
			modules[name[:i]] = true
		}
	}
	for name := range funcs.Map() {
		add(name)
	}
	assets, _ := core.AssetNames()
	for _, asset := range assets {
		if name, ok := strings.CutPrefix(path.Dir(asset), funcs.CoreDir); ok {
			modules[name] = true
		}
	}
	return modules
})

func (w *completionWorkspace) importPaths(o *completionItems) {
	add := func(name string, kind int, detail string) {
		if !strings.HasPrefix(name, o.context.Prefix) || strings.ContainsAny(name, "\"\r\n") {
			return
		}
		insertion := name
		if !o.context.ImportQuoted {
			insertion = "\"" + name + "\""
		} else if o.context.ImportUnclosed {
			insertion += "\""
		}
		o.add(name, name, insertion, kind, detail)
	}
	for name := range completionSystemModules() {
		add(name, completionModule, "standard library module")
	}
	prefix := o.context.Prefix
	if w.entry == "" || strings.ContainsAny(prefix, ":\\") || path.IsAbs(prefix) {
		return
	}
	base := filepath.Dir(w.entry)
	dir := filepath.Join(base, path.Dir(prefix))
	if strings.HasSuffix(prefix, "/") {
		dir = filepath.Join(base, prefix)
	}
	local := func(name string, isDir bool) {
		if name == w.entry {
			return
		}
		relative, err := filepath.Rel(base, name)
		if err != nil {
			return
		}
		kind, detail := completionFile, "MCL source file"
		if isDir {
			relative += "/"
			kind, detail = completionFolder, "directory"
		} else if filepath.Ext(name) != interfaces.DotFileNameExtension {
			return
		}
		if _, err := langUtil.ParseImportName(relative); err == nil {
			add(relative, kind, detail)
		}
	}
	snapshot := w.server.snapshot()
	if w.open() {
		g := w.graph
		root := g.root.Name()
		if dir != root && !workspacePathWithin(root, dir) {
			return
		}
		var handle *os.File
		if dir == root {
			handle, _ = g.root.Open(".")
		} else if info, err := g.stat(dir); err == nil && info.IsDir() {
			handle, _ = g.root.Open(g.relative(dir))
		}
		if handle != nil {
			defer handle.Close()
			entries, _ := handle.ReadDir(workspaceMaxScanEntries)
			for _, entry := range entries {
				if entry.Type().IsRegular() || entry.IsDir() {
					local(filepath.Join(dir, entry.Name()), entry.IsDir())
				}
			}
		}
	}
	for filename := range snapshot.files {
		if filepath.Dir(filename) == dir {
			local(filename, false)
		} else if relative, ok := strings.CutPrefix(filename, dir+string(filepath.Separator)); ok {
			if first, _, directory := strings.Cut(relative, string(filepath.Separator)); directory {
				local(filepath.Join(dir, first), true)
			}
		}
	}
}
