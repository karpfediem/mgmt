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
	"os"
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
	return s.workspace.candidates(ctx, s.roots, s.modulePath, snapshot.files, snapshot.ambiguous, target)
}

func (s *server) sharedModuleSource(path string) bool {
	return workspacePathWithin(s.modulePath, path)
}

func (s *server) sharedWorkspaceCandidates(ctx context.Context, snapshot *referenceSnapshot, target string) *workspaceDiscovery {
	return s.workspace.discover(ctx, s.roots, s.modulePath, snapshot.files, snapshot.ambiguous, target, true, nil)
}

func (i *workspaceIndex) candidates(ctx context.Context, roots []string, modulePath string, overlay map[string]string, ambiguous map[string]bool, target string) *workspaceDiscovery {
	return i.discover(ctx, roots, modulePath, overlay, ambiguous, target, workspacePathWithin(modulePath, target), nil)
}

func (i *workspaceIndex) discover(ctx context.Context, roots []string, modulePath string, overlay map[string]string, ambiguous map[string]bool, target string, shared bool, importQuery *workspaceImportQuery) *workspaceDiscovery {
	if ctx.Err() != nil || filepath.Ext(target) != interfaces.DotFileNameExtension {
		return nil
	}
	target = filepath.Clean(target)
	w := i.configuredInputs(ctx, roots, modulePath, overlay, ambiguous, target, false)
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
		if !shared && !workspacePathWithin(w.rootPath, name) && !workspacePathWithin(modulePath, name) {
			return false
		}
		return workspacePathWithin(w.boundary(name), name)
	}
	g := newWorkspaceGraph(w)
	g.importQuery = importQuery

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
	w := index.configuredInputs(ctx, s.roots, s.modulePath, snapshot.files, snapshot.ambiguous, target, true)
	if w == nil {
		return nil
	}
	return newWorkspaceGraph(w)
}

func (i *workspaceIndex) configuredInputs(ctx context.Context, roots []string, modulePath string, overlay map[string]string, ambiguous map[string]bool, target string, forward bool) *workspaceInputs {
	root := openDiscoveryRoot(roots, target)
	if root == nil && workspacePathWithin(modulePath, target) {
		root, _ = openGuardedRoot(modulePath)
	}
	overlayRoot := ""
	if root == nil {
		if _, open := overlay[target]; !forward || !open {
			return nil
		}
		overlayRoot = filepath.Dir(target)
	}
	w := i.inputs(ctx, overlayRoot, root, overlay, ambiguous)
	w.imports = analysis.WorkspaceImports{ModulePath: modulePath}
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
			if imp := workspaceImport(statement.Name); imp != nil {
				file.imports = append(file.imports, imp)
			}
		}
		return nil
	})
	return file
}

// Only filesystem imports contribute edges to the workspace graph.
func workspaceImport(name string) *interfaces.ImportData {
	imp, err := langUtil.ParseImportName(name)
	if err != nil || imp.IsSystem {
		return nil
	}
	return imp
}

type workspaceImportQuery struct {
	source      string
	position    position
	hover       bool // unlike definition, hover also covers explicit aliases
	span        docSpan
	alias       string
	selected    *interfaces.ImportData
	checked     bool
	hasMetadata bool
	targets     []workspaceImportTarget
}

type workspaceImportTarget struct {
	source string
	plain  *workspaceProgram // nil when the importer is a metadata main
}

func (q *workspaceImportQuery) at(text string) *interfaces.ImportData {
	if q.checked {
		return q.selected
	}
	q.checked = true
	offset, ok := offsetAt(text, q.position)
	if !ok || !strings.Contains(text[strings.LastIndexByte(text[:offset], '\n')+1:offset], "import") {
		return nil
	}
	file := parseDocFile(text, offset)
	if file == nil {
		return nil
	}
	_ = file.program.Apply(func(node interfaces.Node) error {
		if imp, ok := node.(*ast.StmtImport); ok {
			span := file.importPathSpan(imp)
			if !span.touches(offset) {
				if !q.hover {
					return nil
				}
				span = file.importAliasSpan(imp, span, offset)
			}
			if span != (docSpan{}) {
				q.selected = workspaceImport(imp.Name)
				q.span, q.alias = span, imp.Alias
			}
		}
		return nil
	})
	return q.selected
}

func (q *workspaceImportQuery) result(d *workspaceDiscovery, snapshot *referenceSnapshot, format string) any {
	var path string
	for _, target := range q.targets {
		if q.hasMetadata && target.plain != nil && len(target.plain.importers) == 0 {
			// A metadata-owned main is also inventoried as a plain file.
			// Do not let that artificial entry bypass the module search order.
			continue
		}
		if path != "" && path != target.source {
			return nil // caller metadata selects different modules for this import
		}
		path = target.source
	}
	if path == "" {
		return nil
	}
	if q.hover {
		card := workspaceModuleCard(format, q.alias, q.selected, path, d.sources[path])
		return card.result(d.sources[q.source], q.span)
	}
	uri := snapshot.uris[path]
	if uri == "" {
		uri, _ = workspaceSource(d, path)
	}
	return location{URI: uri}
}

// The same path may resolve remote imports differently under different parent
// metadata. Memoize compiler input contexts, not just filenames.
type workspaceProgramKey struct {
	input     string
	parent    *interfaces.Metadata
	workspace string
}

type workspaceProgram struct {
	entry     string
	source    string
	importers []*workspaceProgram
}

type workspaceGraph struct {
	*workspaceInputs
	states         map[workspaceProgramKey]*workspaceProgram
	active         map[string]bool
	byFile         map[string][]*workspaceProgram
	plain          interfaces.Metadata // single-file input: no implicit module path
	importQuery    *workspaceImportQuery
	checkoutInputs map[string]struct{}
	entryWorkspace string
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

// programSource selects the MCL source for a guarded compiler input. A
// selected metadata file with no readable main never falls back to main.mcl.
func (g *workspaceGraph) programSource(name string, file *workspaceSyntax) (string, *workspaceSyntax) {
	if filepath.Base(name) != interfaces.MetadataFilename {
		return name, file
	}
	if file == nil || file.metadata == nil {
		return "", nil
	}
	source := filepath.Join(filepath.Dir(name), file.metadata.Main)
	if filepath.Ext(source) != interfaces.DotFileNameExtension {
		return "", nil
	}
	return source, g.read(source)
}

func (g *workspaceGraph) visit(input string, parent *interfaces.Metadata, depth int) *workspaceProgram {
	if g.incomplete || g.ctx.Err() != nil {
		return nil
	}
	name := filepath.Clean(input)
	if depth == 0 {
		g.entryWorkspace = g.imports.ForEntry(name).EntryWorkspace
	}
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
	key := workspaceProgramKey{input: name, parent: parent, workspace: g.entryWorkspace}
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
	source, main := g.programSource(name, file)
	if main == nil {
		return nil
	}
	if isMetadata {
		metadata = *file.metadata
		metadata.Metadata = parent
		if metadata.SetAbsSelfPath(base) != nil {
			return nil
		}
		childParent = &metadata
		if metadata.Path == "" && !metadata.ParentPathBlock {
			// With no search path or block of its own, the metadata is
			// transparent when used as the parent of another input.
			childParent = parent
		}
	}
	if main.importsUnknown {
		g.renameIncomplete = true
	}

	state := &workspaceProgram{source: source}
	if q := g.importQuery; q != nil && q.source == source {
		if imp := q.at(main.text); imp != nil {
			q.hasMetadata = q.hasMetadata || isMetadata
			if next := g.importInput(base, &metadata, imp); next != "" {
				next = filepath.Clean(next)
				if target, input := g.programSource(next, g.read(next)); input != nil {
					candidate := workspaceImportTarget{source: target}
					if !isMetadata {
						candidate.plain = state
					}
					q.targets = append(q.targets, candidate)
				}
			}
		}
	}
	g.states[key] = state
	g.byFile[source] = append(g.byFile[source], state)
	g.active[name] = true
	defer delete(g.active, name)
	for _, imp := range main.imports {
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
	policy := g.imports
	policy.EntryWorkspace = g.entryWorkspace
	name, err := policy.Resolve(base, metadata, imp, func(candidate string) bool {
		return g.read(candidate) != nil || g.blocked[candidate]
	}, g.discoverCheckoutMetadata)
	if err != nil {
		return ""
	}
	return name
}

func (g *workspaceGraph) discoverCheckoutMetadata(metadata, workspace string) string {
	dir := filepath.Dir(metadata)
	if g.checkoutInputs == nil {
		g.checkoutInputs = make(map[string]struct{})
	}
	g.checkoutInputs[dir] = struct{}{}
	g.checkoutInputs[metadata] = struct{}{}
	g.checkoutInputs[filepath.Join(checkoutStateDirectory(dir), checkoutStateFile)] = struct{}{}

	info, err := g.stat(dir)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		return ""
	}
	moduleRoot := g.imports.ModulePath
	if moduleRoot == "" && workspace != "" {
		moduleRoot = filepath.Join(workspace, interfaces.ModuleDirectory)
	}
	selection := managedCheckoutMetadata(dir, moduleRoot, workspace)
	if selection.target == "" {
		return ""
	}
	if g.imports.CheckoutRoots == nil {
		g.imports.CheckoutRoots = make(map[string]analysis.WorkspaceCheckoutRoot)
	}
	boundary := analysis.WorkspaceCheckoutRoot{Workspace: selection.workspace}
	if selection.workspace == "" {
		boundary.Module = selection.target
	}
	if previous, known := g.imports.CheckoutRoots[selection.boundary]; known && previous != boundary {
		return "" // one physical input cannot inherit two different workspace authorities
	}
	g.imports.CheckoutRoots[selection.boundary] = boundary
	physical := filepath.Join(selection.target, interfaces.MetadataFilename)
	if g.imports.CheckoutMetadata == nil {
		g.imports.CheckoutMetadata = make(map[string]string)
		g.imports.CheckoutWorkspaces = make(map[string]string)
	}
	g.imports.CheckoutMetadata[metadata] = physical
	g.imports.CheckoutWorkspaces[metadata] = selection.workspace
	// A failed read of the selected file must not fall through to a
	// different dependency or present a Download Module action.
	if g.read(physical) == nil {
		g.blocked[physical] = true
	}
	return physical
}
