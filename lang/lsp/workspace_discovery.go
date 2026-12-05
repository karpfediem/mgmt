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
	"io"
	"path/filepath"
	"slices"
	"strings"

	"github.com/purpleidea/mgmt/lang/analysis"
	"github.com/purpleidea/mgmt/lang/ast"
	"github.com/purpleidea/mgmt/lang/interfaces"
	"github.com/purpleidea/mgmt/lang/parser"
	langUtil "github.com/purpleidea/mgmt/lang/util"
)

const (
	workspaceMaxImportDepth = 128
	workspaceMaxGraphStates = 32_768
)

// workspaceDiscovery is one root-confined view of the inputs needed by the
// compiler. Its reverse graph selects programs; it never binds identifiers.
type workspaceDiscovery struct {
	root             string
	imports          analysis.WorkspaceImports
	entries          []string
	sources          map[string]string
	blocked          map[string]bool
	byFile           map[string][]*workspaceProgram
	incomplete       bool
	shared           bool
	renameIncomplete bool
}

func (d *workspaceDiscovery) compiler(files map[string]string) *analysis.WorkspaceSnapshot {
	return analysis.NewWorkspaceSnapshotWithImports(d.root, files, d.blocked, d.imports)
}

func (d *workspaceDiscovery) entriesFor(target string) []string {
	var entries []string
	d.visitDependents(target, func(program *workspaceProgram) {
		if program.entry != "" {
			entries = append(entries, program.entry)
		}
	})
	slices.Sort(entries)
	return entries
}

func (d *workspaceDiscovery) metadataOwns(source string) bool {
	for _, program := range d.byFile[source] {
		if filepath.Base(program.entry) == interfaces.MetadataFilename {
			return true
		}
	}
	return false
}

func (d *workspaceDiscovery) visitDependents(target string, visit func(*workspaceProgram)) {
	pending := append([]*workspaceProgram(nil), d.byFile[target]...)
	seen := make(map[*workspaceProgram]bool)
	for len(pending) > 0 {
		last := len(pending) - 1
		program := pending[last]
		pending = pending[:last]
		if seen[program] {
			continue
		}
		seen[program] = true
		visit(program)
		pending = append(pending, program.importers...)
	}
}

func (s *server) workspaceCandidates(ctx context.Context, snapshot *referenceSnapshot, target string) *workspaceDiscovery {
	return s.workspace.candidates(ctx, s.roots, snapshot.files, snapshot.ambiguous, target, s.moduleRoots...)
}

func (s *server) sharedModuleSource(path string) bool {
	return slices.ContainsFunc(s.moduleRoots, func(root string) bool { return workspacePathWithin(root, path) })
}

func (s *server) sharedWorkspaceCandidates(ctx context.Context, snapshot *referenceSnapshot, target string) *workspaceDiscovery {
	return s.workspace.discover(ctx, s.roots, s.moduleRoots, snapshot.files, snapshot.ambiguous, target, true)
}

func (i *workspaceIndex) candidates(ctx context.Context, roots []string, overlay map[string]string, ambiguous map[string]bool, target string, moduleRoots ...string) *workspaceDiscovery {
	return i.discover(ctx, roots, moduleRoots, overlay, ambiguous, target, slices.ContainsFunc(moduleRoots, func(root string) bool { return workspacePathWithin(root, target) }))
}

func (i *workspaceIndex) discover(ctx context.Context, roots, moduleRoots []string, overlay map[string]string, ambiguous map[string]bool, target string, shared bool) *workspaceDiscovery {
	if ctx.Err() != nil || filepath.Ext(target) != interfaces.DotFileNameExtension {
		return nil
	}
	target = filepath.Clean(target)
	w := i.configuredInputs(ctx, roots, moduleRoots, overlay, ambiguous, target, false)
	if w == nil {
		return nil
	}
	defer w.close()
	scanRoots := w.imports.WorkspaceRoots
	if shared {
		w.addLooseOverlayRoots()
	} else {
		scanRoots = []string{w.rootPath}
	}
	consider := func(name string) bool {
		if !shared && !workspacePathWithin(w.rootPath, name) &&
			!slices.ContainsFunc(moduleRoots, func(root string) bool { return workspacePathWithin(root, name) }) {
			return false
		}
		return workspacePathWithin(w.boundary(name), name)
	}
	g := newWorkspaceGraph(w)

	// Always consider the query source (even when it lives in an excluded
	// directory, or the inventory hits its limit).
	g.addEntry(target)
	// A dependency may itself be the query, even if its module directory
	// is not inventoried as a source of independent programs.
	g.visitMetadata(target, func(entry string) bool {
		g.addEntry(entry)
		return true
	})
	sharedCovered := shared || len(w.imports.WorkspaceRoots) == 1 && w.imports.WorkspaceRoots[0] == w.rootPath
	for name := range ambiguous {
		if !workspaceSourceName(name) {
			continue
		}
		if consider(name) {
			w.renameIncomplete = true
		} else if !shared {
			sharedCovered = false
		}
	}
	var open []string
	for name := range overlay {
		if name == target || !workspaceSourceName(name) {
			continue
		}
		if consider(name) {
			open = append(open, name)
		} else if !shared {
			sharedCovered = false
		}
	}
	slices.Sort(open)
	for _, name := range open {
		if !w.incomplete && w.read(name) == nil {
			w.renameIncomplete = true
		}
		g.addEntry(name)
	}
	var entries []string
	remaining := workspaceMaxScanEntries
	for _, root := range scanRoots {
		entries = append(entries, w.walkFrom(root, &remaining)...)
	}
	slices.Sort(entries)
	for _, name := range entries {
		if !w.incomplete && w.read(name) == nil {
			w.renameIncomplete = true
		}
		g.addEntry(name)
	}
	i.saved, i.open = w.saved, w.open

	discovery := g.discovery(target)
	discovery.shared = sharedCovered
	return discovery
}

func (s *server) forwardWorkspace(ctx context.Context, target string) *workspaceGraph {
	return s.forwardWorkspaceWithIndex(ctx, &workspaceIndex{}, target)
}

func (s *server) forwardWorkspaceWithIndex(ctx context.Context, index *workspaceIndex, target string) *workspaceGraph {
	if ctx.Err() != nil || !filepath.IsAbs(target) || !workspaceSourceName(target) {
		return nil
	}
	snapshot := s.snapshot()
	w := index.configuredInputs(ctx, s.roots, s.moduleRoots, snapshot.files, snapshot.ambiguous, target, true)
	if w == nil {
		return nil
	}
	return newWorkspaceGraph(w)
}

func (i *workspaceIndex) configuredInputs(ctx context.Context, roots, moduleRoots []string, overlay map[string]string, ambiguous map[string]bool, target string, forward bool) *workspaceInputs {
	root := openDiscoveryRoot(roots, target)
	if root == nil {
		root = openDiscoveryRoot(moduleRoots, target)
	}
	overlayRoot := ""
	if root == nil {
		if _, open := overlay[target]; !forward || !open {
			return nil
		}
		overlayRoot = filepath.Dir(target)
	}
	w := i.inputs(ctx, overlayRoot, root, overlay, ambiguous)
	w.imports.ModuleRoots = moduleRoots
	w.imports.WorkspaceRoots = nil
	w.imports.OverlayRoots = nil
	for _, path := range roots {
		if filepath.IsAbs(path) && filepath.Dir(path) != path {
			w.imports.WorkspaceRoots = append(w.imports.WorkspaceRoots, path)
		}
	}
	if forward && root == nil {
		w.addLooseOverlayRoots()
	}
	return w
}

func (w *workspaceInputs) addLooseOverlayRoots() {
	var roots []string
	add := func(name string) {
		if !workspaceSourceName(name) {
			return
		}
		dir := filepath.Dir(name)
		if w.imports.Boundary(dir) == "" && !slices.Contains(roots, dir) {
			roots = append(roots, dir)
		}
	}
	for name := range w.overlay {
		add(name)
	}
	// A conflicting pair of loose URIs removes their source from overlay,
	// but can still hide an importer of a shared declaration.
	for name := range w.ambiguous {
		add(name)
	}
	w.imports.OverlayRoots = roots
}

type workspaceSyntax struct {
	text           string
	imports        []*interfaces.ImportData
	metadata       *interfaces.Metadata
	importsUnknown bool
}

func parseWorkspaceSyntax(name, text string) *workspaceSyntax {
	file := &workspaceSyntax{text: text}
	if filepath.Base(name) == interfaces.MetadataFilename {
		file.metadata, _ = interfaces.ParseMetadata(strings.NewReader(text))
		file.importsUnknown = file.metadata == nil
		return file
	}
	// The lexer spells this keyword literally. This cheap negative check
	// avoids parsing import-free files; only AST nodes can add an edge.
	if !strings.Contains(text, "import") {
		return file
	}
	program, err := parser.LexParse(io.MultiReader(strings.NewReader(text), strings.NewReader("\n")))
	if err != nil || program == nil {
		// Parser recovery can fail after a real import. A mention in a
		// comment or a literal cannot hide a reverse dependency.
		_, tokens, _ := parser.LexParseWithSemanticTokens(text)
		file.importsUnknown = slices.ContainsFunc(tokens, func(token parser.TokenSpan) bool {
			return token.Type == "keyword" && text[token.Start:token.End] == "import"
		})
		return file
	}
	_ = program.Apply(func(node interfaces.Node) error {
		if statement, ok := node.(*ast.StmtImport); ok {
			if imp, err := langUtil.ParseImportName(statement.Name); err == nil &&
				(!imp.IsSystem || strings.ContainsRune(imp.Name, '/') && !completionSystemModules()[imp.Name]) {
				file.imports = append(file.imports, imp)
			}
		}
		return nil
	})
	return file
}

// The same path may resolve remote imports differently under different parent
// metadata. Memoize compiler input contexts, not just filenames.
type workspaceProgramKey struct {
	input  string
	parent *interfaces.Metadata
}

type workspaceProgram struct {
	entry     string
	source    string
	importers []*workspaceProgram
}

type workspaceGraph struct {
	*workspaceInputs
	states map[workspaceProgramKey]*workspaceProgram
	active  map[string]bool
	byFile  map[string][]*workspaceProgram
	plain   interfaces.Metadata // single-file input: no implicit module path
}

func newWorkspaceGraph(w *workspaceInputs) *workspaceGraph {
	return &workspaceGraph{
		workspaceInputs: w,
		states:          make(map[workspaceProgramKey]*workspaceProgram),
		active:          make(map[string]bool),
		byFile:          make(map[string][]*workspaceProgram),
	}
}

func (g *workspaceGraph) compiler() *analysis.WorkspaceSnapshot {
	return analysis.NewWorkspaceSnapshotWithImports(g.rootPath, g.sources, g.blocked, g.imports)
}

func (g *workspaceGraph) discovery(target string) *workspaceDiscovery {
	d := &workspaceDiscovery{
		root: g.rootPath, imports: g.imports, sources: g.sources, blocked: g.blocked, byFile: g.byFile,
		incomplete:       g.incomplete || g.oversized[target],
		renameIncomplete: g.renameIncomplete,
	}
	d.entries = d.entriesFor(target)
	return d
}

func (g *workspaceGraph) metadataEntry(source string) string {
	entry := source
	g.visitMetadata(source, func(name string) bool {
		entry = name
		return false
	})
	return entry
}

func (g *workspaceGraph) visitMetadata(source string, visit func(string) bool) {
	if filepath.Ext(source) != interfaces.DotFileNameExtension {
		return
	}
	boundary := g.boundary(source)
	for dir := filepath.Dir(source); dir != "" && boundary != ""; dir = filepath.Dir(dir) {
		name := filepath.Join(dir, interfaces.MetadataFilename)
		if file := g.read(name); file != nil && file.metadata != nil &&
			filepath.Join(dir, file.metadata.Main) == source && !visit(name) {
			return
		}
		if dir == boundary || filepath.Dir(dir) == dir {
			break
		}
	}
}

func (g *workspaceGraph) addEntry(input string) {
	input = filepath.Clean(input)
	if program := g.visit(input, nil, 0); program != nil {
		program.entry = input
	}
}

func (g *workspaceGraph) visit(input string, parent *interfaces.Metadata, depth int) *workspaceProgram {
	if g.incomplete || g.ctx.Err() != nil {
		return nil
	}
	name := filepath.Clean(input)
	isMetadata := filepath.Base(name) == interfaces.MetadataFilename
	file := g.read(name)
	if file != nil && isMetadata && file.importsUnknown {
		g.renameIncomplete = true
	}
	if file == nil || isMetadata && file.metadata == nil {
		return nil
	}
	if !isMetadata || file.metadata.ParentPathBlock {
		parent = nil // neither form can consult inherited module paths
	}
	key := workspaceProgramKey{input: name, parent: parent}
	if state := g.states[key]; state != nil {
		return state
	}
	if g.active[name] {
		return nil
	}
	if depth >= workspaceMaxImportDepth || len(g.states) >= workspaceMaxGraphStates {
		g.incomplete = true
		return nil
	}

	base := filepath.Dir(name) + string(filepath.Separator)
	metadata := interfaces.Metadata{Main: filepath.Base(name)}
	childParent := &g.plain
	source := name
	if isMetadata {
		metadata = *file.metadata
		metadata.Metadata = parent
		if metadata.SetAbsSelfPath(base) != nil {
			return nil
		}
		source = filepath.Clean(base + metadata.Main)
		if filepath.Ext(source) != interfaces.DotFileNameExtension {
			return nil
		}
		if file = g.read(source); file == nil {
			return nil
		}
		childParent = &metadata
		if metadata.Path == "" && !metadata.ParentPathBlock {
			// With no search path or block of its own, the metadata is
			// transparent when used as the parent of another input.
			childParent = parent
		}
	}
	if file.importsUnknown {
		g.renameIncomplete = true
	}

	state := &workspaceProgram{source: source}
	g.states[key] = state
	g.byFile[source] = append(g.byFile[source], state)
	g.active[name] = true
	defer delete(g.active, name)
	for _, imp := range file.imports {
		if g.ctx.Err() != nil {
			break
		}
		if next := g.importInput(base, &metadata, imp); next != "" {
			if dependency := g.visit(next, childParent, depth+1); dependency != nil {
				dependency.importers = append(dependency.importers, state)
			}
		}
	}
	return state
}

func (g *workspaceGraph) importInput(base string, metadata *interfaces.Metadata, imp *interfaces.ImportData) string {
	name, err := g.imports.Resolve(base, metadata, imp, func(candidate string) bool {
		return g.read(candidate) != nil || g.blocked[candidate]
	})
	if err != nil {
		return ""
	}
	return name
}
