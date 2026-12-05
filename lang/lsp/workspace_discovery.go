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

	"github.com/purpleidea/mgmt/lang/ast"
	"github.com/purpleidea/mgmt/lang/interfaces"
	"github.com/purpleidea/mgmt/lang/parser"
	langUtil "github.com/purpleidea/mgmt/lang/util"
	"github.com/purpleidea/mgmt/util"
)

const (
	workspaceMaxImportDepth = 128
	workspaceMaxGraphStates = 32_768
)

// workspaceDiscovery is one root-confined view of the inputs needed by the
// compiler. Its reverse graph selects programs; it never binds identifiers.
type workspaceDiscovery struct {
	root             string
	entries          []string
	sources          map[string]string
	blocked          map[string]bool
	byFile           map[string][]*workspaceProgram
	incomplete       bool
	renameIncomplete bool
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

func (i *workspaceIndex) candidates(ctx context.Context, roots []string, overlay map[string]string, ambiguous map[string]bool, target string) *workspaceDiscovery {
	if ctx.Err() != nil || filepath.Ext(target) != interfaces.DotFileNameExtension {
		return nil
	}
	target = filepath.Clean(target)
	root := openDiscoveryRoot(roots, target)
	if root == nil {
		return nil
	}
	defer root.Close()
	if i.root != root.Name() {
		i.saved = nil
		i.open = nil
		i.root = root.Name()
	}
	w := &workspaceInputs{
		ctx:          ctx,
		root:         root,
		overlay:      overlay,
		ambiguous:    ambiguous,
		previous:     i.saved,
		saved:        make(map[string]workspaceSavedInput),
		previousOpen: i.open,
		open:         make(map[string]*workspaceSyntax),
		stats:        make(map[string]workspacePathInfo),
		parsed:       make(map[string]*workspaceSyntax),
		sources:      make(map[string]string),
		blocked:      make(map[string]bool),
		oversized:    make(map[string]bool),
		remaining:    workspaceMaxSourceBytes,
	}
	g := &workspaceGraph{
		workspaceInputs: w,
		modules:         filepath.Join(root.Name(), interfaces.ModuleDirectory) + string(filepath.Separator),
		states:          make(map[workspaceProgramKey]*workspaceProgram),
		active:          make(map[string]bool),
		byFile:          make(map[string][]*workspaceProgram),
	}

	// Always consider the query source (even when it lives in an excluded
	// directory, or the inventory hits its limit).
	g.addEntry(target)
	// A dependency may itself be the query, even if its module directory
	// is not inventoried as a source of independent programs.
	for dir := filepath.Dir(target); ; dir = filepath.Dir(dir) {
		name := filepath.Join(dir, interfaces.MetadataFilename)
		file := w.read(name)
		if file != nil && file.metadata != nil && filepath.Join(dir, file.metadata.Main) == target {
			g.addEntry(name)
		}
		if dir == root.Name() {
			break
		}
	}
	for name := range ambiguous {
		if workspacePathWithin(root.Name(), name) {
			w.renameIncomplete = true
		}
	}
	var open []string
	for name := range overlay {
		if name != target && workspaceSourceName(name) && workspacePathWithin(root.Name(), name) {
			open = append(open, name)
		}
	}
	slices.Sort(open)
	for _, name := range open {
		if !w.incomplete && w.read(name) == nil {
			w.renameIncomplete = true
		}
		g.addEntry(name)
	}
	entries := w.walk(workspaceMaxScanEntries)
	slices.Sort(entries)
	for _, name := range entries {
		if !w.incomplete && w.read(name) == nil {
			w.renameIncomplete = true
		}
		g.addEntry(name)
	}
	i.saved, i.open = w.saved, w.open

	d := &workspaceDiscovery{
		root: root.Name(), sources: w.sources, blocked: w.blocked, byFile: g.byFile,
		incomplete:       w.incomplete || w.oversized[target],
		renameIncomplete: w.renameIncomplete,
	}
	d.entries = d.entriesFor(target)
	return d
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
			if imp, err := langUtil.ParseImportName(statement.Name); err == nil && !imp.IsSystem {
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
	modules string
	states  map[workspaceProgramKey]*workspaceProgram
	active  map[string]bool
	byFile  map[string][]*workspaceProgram
	plain   interfaces.Metadata // single-file input: no implicit module path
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
	if imp.IsLocal {
		// Match the compiler's local path and directory-input rules. The
		// default main filename is consulted only for a real directory import.
		name := filepath.Clean(base + util.Dirname(metadata.Main) + imp.Path)
		if imp.IsFile {
			return name
		}
		entry := filepath.Join(name, interfaces.MetadataFilename)
		if g.read(entry) != nil || g.blocked[entry] {
			return entry
		}
		return filepath.Join(name, interfaces.MainFilename)
	}

	// The compiler also resolves remote imports from already-present local
	// module paths. Discovery uses the same search order and never downloads.
	if !ast.RequireStrictModulePath {
		paths, err := interfaces.FindModulesPathList(metadata, base, g.modules)
		if err != nil {
			return ""
		}
		for _, path := range paths {
			entry := filepath.Clean(path + imp.Path + interfaces.MetadataFilename)
			if g.read(entry) != nil || g.blocked[entry] {
				return entry
			}
		}
	}
	path, err := interfaces.FindModulesPath(metadata, base, g.modules)
	if err != nil {
		return ""
	}
	return filepath.Clean(path + imp.Path + interfaces.MetadataFilename)
}
