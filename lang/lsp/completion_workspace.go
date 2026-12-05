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
	"io/fs"
	"path"
	"path/filepath"
	"strings"

	"github.com/purpleidea/mgmt/lang/analysis"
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
	w.graph = w.server.forwardWorkspace(w.ctx, w.entry)
	return w.graph != nil
}

func (w *completionWorkspace) close() {
	if w.graph != nil {
		w.graph.close()
	}
}

func (w *completionWorkspace) importScope(imp *interfaces.ImportData, classDocs bool) analysis.CompletionImportExports {
	const untitled = "/untitled.mcl"
	analyze := func(snapshot *analysis.WorkspaceSnapshot, entry, metadataPath string) analysis.CompletionImportExports {
		if classDocs {
			return snapshot.CompletionImportScopeWithClasses(w.ctx, entry, metadataPath, imp.Name)
		}
		var exports analysis.CompletionImportExports
		exports.Variables, exports.Functions, exports.Classes = snapshot.CompletionImportScope(w.ctx, entry, metadataPath, imp.Name)
		return exports
	}
	// Native modules can be completed in untitled documents and never touch
	// the filesystem, even if a workspace is open.
	if imp.IsSystem && (w.entry == "" || nativeCatalog().modules[imp.Name] != nil || !strings.ContainsRune(imp.Name, '/')) {
		return analyze(analysis.NewWorkspaceSnapshot("/", nil, nil), untitled, "")
	}
	if !w.open() {
		return analysis.CompletionImportExports{}
	}
	g := w.graph
	metadataPath, metadata := w.metadata(g.boundary(w.entry), func(name string) *interfaces.Metadata {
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
	return analyze(g.compiler(), w.entry, metadataPath)
}

func (w *completionWorkspace) importClass(imp *interfaces.ImportData, name string) (analysis.CompletionClassDeclaration, bool) {
	exports := w.importScope(imp, true)
	declaration, ok := exports.ClassDeclarations[name]
	return declaration, ok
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

func (w *completionWorkspace) importPaths(o *completionItems) {
	add := func(name string, kind int, detail string, docs ...docTarget) {
		if !strings.HasPrefix(name, o.context.Prefix) || strings.ContainsAny(name, "\"\r\n") {
			return
		}
		insertion := name
		if !o.context.ImportQuoted {
			insertion = "\"" + name + "\""
		} else if o.context.ImportUnclosed {
			insertion += "\""
		}
		o.add(name, name, insertion, kind, detail, docs...)
	}
	for name := range nativeCatalog().modules {
		if strings.HasPrefix(name, o.context.Prefix) {
			add(name, completionModule, "standard library module", docTarget{Module: nativeCatalog().module(name)})
		}
	}
	prefix := o.context.Prefix
	if w.entry == "" || strings.ContainsAny(prefix, ":\\") || path.IsAbs(prefix) {
		return
	}
	base := filepath.Dir(w.entry)
	if !w.open() || !w.graph.imports.AllowsRelative(base, prefix) {
		return
	}
	g := w.graph
	dir := filepath.Join(base, path.Dir(prefix))
	if strings.HasSuffix(prefix, "/") {
		dir = filepath.Join(base, prefix)
	}
	local := func(name string, isDir bool) {
		if name == w.entry {
			return
		}
		relative, err := filepath.Rel(base, name)
		if err != nil || !g.imports.AllowsRelative(base, relative) {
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
	root := g.imports.Boundary(dir)
	if disk, err := g.disk(root); err == nil {
		remaining := workspaceMaxScanEntries
		info, err := g.stat(dir)
		if dir == root || err == nil && info.IsDir() {
			g.walkDirectory(disk, root, dir, info, &remaining, func(name string, entry fs.DirEntry) {
				if entry.Type().IsRegular() || entry.IsDir() {
					local(name, entry.IsDir())
				}
			})
		}
	}
	for filename := range g.overlay {
		if filepath.Dir(filename) == dir {
			if g.read(filename) != nil {
				local(filename, false)
			}
		} else if relative, ok := strings.CutPrefix(filename, workspaceRootPrefix(dir)); ok {
			if first, _, directory := strings.Cut(relative, string(filepath.Separator)); directory && g.read(filename) != nil {
				local(filepath.Join(dir, first), true)
			}
		}
	}
}
