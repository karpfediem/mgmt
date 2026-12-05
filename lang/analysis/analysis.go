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

// Package analysis exposes source information from the static compiler phases.
package analysis

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"io"
	"iter"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/purpleidea/mgmt/engine"
	_ "github.com/purpleidea/mgmt/engine/resources" // register compiler-visible resource schemas
	"github.com/purpleidea/mgmt/lang"
	"github.com/purpleidea/mgmt/lang/ast"
	"github.com/purpleidea/mgmt/lang/inputs"
	"github.com/purpleidea/mgmt/lang/interfaces"
	"github.com/purpleidea/mgmt/lang/interpolate"
	"github.com/purpleidea/mgmt/lang/parser"
	"github.com/purpleidea/mgmt/lang/types"
	"github.com/purpleidea/mgmt/lang/unification"
	"github.com/purpleidea/mgmt/pgraph"
	"github.com/purpleidea/mgmt/util"
)

// Span selects a half-open range [Start, End) in the original UTF-8 bytes.
type Span struct {
	Path       string
	Start, End int
}

// Reference describes a compiler-resolved source use. Declaration selects
// the declared name, or is zero when no unique source declaration is known.
// Type is reported only for variable values with an agreed checked type.
type Reference struct {
	Declaration Span
	Type        string
	// Registry is the canonical name of a native binding, or empty.
	Registry string
	// Embedded is true for a registry binding implemented in bundled MCL.
	Embedded bool
}

// Result indexes written declarations and uses in a scoped source snapshot.
type Result struct {
	declarations   map[Span]int // bare name span to token start
	uses           map[string][]occurrence
	sources        map[string]*source
	namespaces     map[string][]occurrence
	namespaceDecls map[Span]struct{}
	systemImports  map[sourcePoint]string
}

type occurrence struct {
	start, end int
	reference  Reference
	ambiguous  bool
	scopeID    int // a compiler target with no declaration in the snapshot
}

type declaration struct {
	span       Span
	tokenStart int // includes the leading '$' when present
}

// Lookup returns the variable, call, or include use at the given byte offset.
// Its declaration and type can be unavailable independently of each other.
func (r *Result) Lookup(path string, byteOffset int) (Reference, bool) {
	use, found := r.useAt(filepath.Clean(path), byteOffset)
	return use.reference, found
}

func (r *Result) useAt(path string, byteOffset int) (occurrence, bool) {
	return occurrenceAt(r.uses[path], byteOffset, false)
}

func occurrenceAt(uses []occurrence, byteOffset int, includeEnd bool) (occurrence, bool) {
	i := sort.Search(len(uses), func(i int) bool { return uses[i].start > byteOffset }) - 1
	if i < 0 || byteOffset > uses[i].end || byteOffset == uses[i].end && !includeEnd {
		return occurrence{}, false
	}
	return uses[i], true
}

// References returns the written uses of the unique source declaration at a
// byte offset, sorted by path and source position. The offset may be in a use
// or in the declaration token (including its leading '$'). If requested, the
// declaration's bare name is included. An offset without a unique source
// declaration returns no spans.
func (r *Result) References(path string, byteOffset int, includeDeclaration bool) []Span {
	target, _ := r.ReferenceTarget(path, byteOffset)
	spans := slices.Collect(r.ReferencesTo(target, includeDeclaration))
	slices.SortFunc(spans, compareSpans)
	return spans
}

// ReferenceTarget resolves a use or declaration to its written declaration.
// A zero span with found=true denotes a known use without a unique source
// declaration; found=false means no indexed occurrence at the offset.
func (r *Result) ReferenceTarget(path string, byteOffset int) (Span, bool) {
	_, target, found := r.BindingAt(path, byteOffset)
	return target, found
}

// ReferencesTo iterates over uses of a specific written declaration in
// unspecified order. It identifies the declaration by its source span rather
// than its spelling or an AST identity. The optional declaration is included
// only if this analysis indexed it.
func (r *Result) ReferencesTo(target Span, includeDeclaration bool) iter.Seq[Span] {
	return func(yield func(Span) bool) {
		if target.Path == "" {
			return
		}
		if includeDeclaration {
			if _, found := r.declarations[target]; found && !yield(target) {
				return
			}
		}
		for path, uses := range r.uses {
			for _, use := range uses {
				if use.reference.Declaration == target && !yield(Span{Path: path, Start: use.start, End: use.end}) {
					return
				}
			}
		}
	}
}

func compareSpans(a, b Span) int {
	if c := cmp.Compare(a.Path, b.Path); c != 0 {
		return c
	}
	if c := cmp.Compare(a.Start, b.Start); c != 0 {
		return c
	}
	return cmp.Compare(a.End, b.End)
}

// Source returns the original text at path in this source snapshot. Workspace
// results contain only .mcl inputs accessed by the compiler, including imports.
func (r *Result) Source(path string) (string, bool) {
	path = filepath.Clean(path)
	file, ok := r.sources[path]
	if !ok || filepath.Ext(path) != interfaces.DotFileNameExtension {
		return "", false
	}
	return file.text, true
}

// Timings measures non-overlapping wall-clock durations for workspace
// analysis. Input includes workspace setup and loading the entry file. Parse
// includes all LexParser calls, including imports. Scope includes compiler
// setup, expansion, resolving and reading imports (except their LexParser
// calls), and collecting bindings. Unify includes solver setup, type checking
// and writeback. Index includes building the returned source index.
type Timings struct {
	Input, Parse, Scope, Unify, Index time.Duration
}

func (t *Timings) start() time.Time {
	if t == nil {
		return time.Time{}
	}
	return time.Now()
}

// Analyze runs parsing, expansion, scoping, and type checking on a snapshot
// of absolute logical .mcl paths and their original contents. File imports are
// resolved against that snapshot, not the host filesystem. On a type checking
// error it returns a scoped result with no types alongside the error. Parse or
// scope errors return no result.
func Analyze(ctx context.Context, entry string, files map[string]string) (*Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	fs := util.NewMemFs()
	sources := make(map[string]*source, len(files))
	for path, text := range files {
		if !filepath.IsAbs(path) || filepath.Ext(path) != interfaces.DotFileNameExtension {
			return nil, fmt.Errorf("invalid snapshot path %q: expected an absolute .mcl path", path)
		}
		path = filepath.Clean(path)
		if _, ok := sources[path]; ok {
			return nil, fmt.Errorf("duplicate snapshot path %q", path)
		}
		if err := fs.MkdirAll(filepath.Dir(path), 0755); err != nil {
			return nil, err
		}
		if err := fs.WriteFile(path, []byte(text), 0644); err != nil {
			return nil, err
		}
		sources[path] = &source{text: text}
	}
	entry = filepath.Clean(entry)
	if _, ok := sources[entry]; !ok {
		return nil, fmt.Errorf("entry %q is not in the source snapshot", entry)
	}
	return analyze(ctx, entry, fs, sources, "/"+interfaces.ModuleDirectory, nil, nil, time.Time{}, withTypes)
}

type analysisMode uint8

const (
	withTypes analysisMode = iota
	bindingsOnly
	documentBindings
	diagnosticsOnly
)

type frontend struct {
	scoped   interfaces.Stmt
	trace    *bindingTrace
	solution *unification.InvariantSolution
}

func analyze(ctx context.Context, entry string, fs engine.Fs, sources map[string]*source, modules string, imports *WorkspaceImports, timings *Timings, started time.Time, mode analysisMode) (*Result, error) {
	compiled, err := compile(ctx, entry, fs, sources, modules, imports, timings, started, mode)
	if compiled.trace == nil {
		return nil, err
	}
	indexStarted := timings.start()
	result := compiled.trace.result(compiled.solution)
	if timings != nil {
		timings.Index = time.Since(indexStarted)
	}
	return result, err
}

func compile(ctx context.Context, entry string, fs engine.Fs, sources map[string]*source, modules string, imports *WorkspaceImports, timings *Timings, started time.Time, mode analysisMode) (frontend, error) {
	input, err := inputs.ParseFileInput(entry, fs)
	if timings != nil {
		timings.Input = time.Since(started)
	}
	if err != nil {
		return frontend{}, err
	}

	// Like the editor's syntax check, allow a buffer without the final LF.
	// The added byte is never stored in the FS or included in a source span.
	parse := func(reader io.Reader) (interfaces.Stmt, error) {
		start := timings.start()
		stmt, err := parser.LexParse(io.MultiReader(reader, strings.NewReader("\n")))
		if timings != nil {
			timings.Parse += time.Since(start)
		}
		return stmt, err
	}
	file := &interfaces.SourceFile{FS: input.FS, Path: input.Base + input.Metadata.Main}
	program, err := parse(bytes.NewReader(input.Main))
	if err != nil {
		return frontend{}, fmt.Errorf("could not parse %s: %w", file.Path, interfaces.ParseErrorAt(err, file))
	}
	scopeStarted := timings.start()
	var entryParse time.Duration
	if timings != nil {
		entryParse = timings.Parse
	}
	importGraph, err := pgraph.NewGraph("importGraph")
	if err != nil {
		if timings != nil {
			timings.Scope = time.Since(scopeStarted)
		}
		return frontend{}, err
	}
	root := &pgraph.SelfVertex{Graph: importGraph}
	importGraph.AddVertex(root)

	logf := func(string, ...interface{}) {}
	data := &interfaces.Data{
		Fs:              input.FS,
		Source:          file,
		FsURI:           input.FS.URI(),
		Base:            input.Base,
		Files:           input.Files,
		Imports:         root,
		Metadata:        input.Metadata,
		Modules:         modules,
		ResolveImport:   imports.resolver(fs),
		LexParser:       parse,
		StrInterpolater: interpolate.StrInterpolate,
		Logf:            logf,
		StaticOnly:      true,
	}
	var trace *bindingTrace
	if mode != diagnosticsOnly {
		trace = newBindingTrace(fs, sources)
		data.OnVariableBinding = trace.bound
		data.OnVariableDeclaration = trace.declared
		data.OnNamedReference = trace.named
		data.Registry = &interfaces.RegistryObserver{
			Binding: trace.registry.recordBinding,
			Alias:   trace.registry.recordAlias,
			Import:  trace.recordImport,
		}
		if mode == documentBindings {
			trace.document = newDocumentTrace()
			data.OnImportReference = trace.importReference
		}
	}
	scoped, err := lang.ScopeProgram(program, data, "")
	if timings != nil {
		timings.Scope = time.Since(scopeStarted) - (timings.Parse - entryParse)
	}
	if err != nil {
		return frontend{}, err
	}
	if err := ctx.Err(); err != nil {
		return frontend{}, err
	}
	if mode == bindingsOnly || mode == documentBindings {
		return frontend{scoped: scoped, trace: trace}, nil
	}

	unifyStarted := timings.start()
	solver, err := unification.LookupDefault()
	var solution *unification.InvariantSolution
	if err == nil {
		var capture *solverCapture
		if mode == withTypes {
			capture = &solverCapture{Solver: solver}
			solver = capture
		}
		unifier := &unification.Unifier{
			AST:          scoped,
			Solver:       solver,
			UnifiedState: types.NewUnifiedState(),
			Logf:         logf,
		}
		if err = unifier.Unify(ctx); err != nil {
			err = fmt.Errorf("could not unify types: %w", err)
		} else if capture != nil {
			solution = capture.solution
		}
	}
	if timings != nil {
		timings.Unify = time.Since(unifyStarted)
	}
	return frontend{scoped: scoped, trace: trace, solution: solution}, err
}

// Keep the per-expression solution, but only expose it when Unify also
// completes the writeback (including the checks made by SetType).
type solverCapture struct {
	unification.Solver
	solution *unification.InvariantSolution
}

func (s *solverCapture) Solve(ctx context.Context, data *unification.Data) (*unification.InvariantSolution, error) {
	solution, err := s.Solver.Solve(ctx, data)
	s.solution = solution
	return solution, err
}

type binding struct {
	span   Span
	target interfaces.Node
}

type bindingTrace struct {
	fs           engine.Fs
	sources      map[string]*source
	uses         map[interfaces.Expr]Span // only variable values contribute solved types
	bindings     []binding
	declarations map[interfaces.Node]declaration
	document     *documentTrace
	registry     registryTrace
}

func newBindingTrace(fs engine.Fs, sources map[string]*source) *bindingTrace {
	return &bindingTrace{
		fs:           fs,
		sources:      sources,
		uses:         make(map[interfaces.Expr]Span),
		declarations: make(map[interfaces.Node]declaration),
	}
}

func (t *bindingTrace) bound(use, target interfaces.Expr) {
	span, exists := t.uses[use]
	if !exists {
		v, ok := use.(*ast.ExprVar)
		if !ok {
			return
		}
		file, path, start, ok := t.start(&v.Textarea)
		if !ok {
			return
		}
		end, ok := file.offset(v.End())
		if !ok || end <= start || !matchesUse(file.text[start:end], v.Name) {
			return
		}
		span = Span{Path: path, Start: start, End: end}
		t.uses[use] = span
	}
	t.bindings = append(t.bindings, binding{span, target})
}

func (t *bindingTrace) named(target interfaces.Node, name *interfaces.Textarea, isDeclaration bool) {
	file, path, start, ok := t.start(name)
	if !ok {
		return
	}
	end, ok := file.offset(name.End())
	if !ok || end <= start {
		return
	}
	span := Span{Path: path, Start: start, End: end}
	if isDeclaration {
		t.recordDeclaration(target, declaration{span: span, tokenStart: start})
	} else {
		t.bindings = append(t.bindings, binding{span, target})
	}
}

func (t *bindingTrace) declared(target interfaces.Expr, name string, location *interfaces.Textarea) {
	file, path, tokenStart, ok := t.start(location)
	if !ok || tokenStart == len(file.text) {
		return
	}
	start := tokenStart
	if file.text[start] == '$' {
		suffix := file.text[start+1:]
		start = len(file.text) - len(strings.TrimLeft(suffix, " \t"))
	}
	end := start + len(name)
	if name == "" || !strings.HasPrefix(file.text[start:], name) ||
		(end < len(file.text) && identifierByte(file.text[end])) {
		return
	}
	t.recordDeclaration(target, declaration{span: Span{Path: path, Start: start, End: end}, tokenStart: tokenStart})
}

func (t *bindingTrace) recordDeclaration(target interfaces.Node, decl declaration) {
	if previous, exists := t.declarations[target]; exists {
		if previous.span != decl.span {
			decl = declaration{}
		} else {
			decl.tokenStart = min(decl.tokenStart, previous.tokenStart)
		}
	}
	t.declarations[target] = decl
}

func (t *bindingTrace) start(location *interfaces.Textarea) (*source, string, int, bool) {
	if location == nil || !location.IsSet() {
		return nil, "", 0, false
	}
	origin := location.SourceFile()
	// Embedded modules can have the same logical paths as snapshot files.
	if origin.FS != t.fs {
		return nil, "", 0, false
	}
	path := filepath.Clean(origin.Path)
	file, ok := t.sources[path]
	if !ok {
		return nil, "", 0, false
	}
	start, ok := file.offset(location.Pos())
	return file, path, start, ok
}

func (t *bindingTrace) result(solution *unification.InvariantSolution) *Result {
	type useGroup struct {
		reference Reference
		ambiguous bool
		scopeID   int
	}
	groups := make(map[Span]useGroup)
	var unwritten map[interfaces.Node]int
	for _, binding := range t.bindings {
		span := binding.span
		declaration := t.declarations[binding.target].span
		identity := t.registry.lookup(binding.target)
		var scopeID int
		if t.document != nil && declaration.Path == "" {
			if unwritten == nil {
				unwritten = make(map[interfaces.Node]int)
			}
			scopeID = unwritten[binding.target]
			if scopeID == 0 {
				scopeID = len(unwritten) + 1
				unwritten[binding.target] = scopeID
			}
		}
		group, seen := groups[span]
		if !seen {
			groups[span] = useGroup{
				reference: Reference{Declaration: declaration, Registry: identity.name, Embedded: identity.embedded},
				scopeID:   scopeID,
			}
		} else if !group.ambiguous {
			switch {
			case group.reference.Declaration != declaration || group.scopeID != scopeID:
				groups[span] = useGroup{ambiguous: true}
			case group.reference.Registry != identity.name || group.reference.Embedded != identity.embedded:
				group.reference.Registry, group.reference.Embedded = "", false
				groups[span] = group
			}
		}
	}
	if solution != nil {
		// Prototypes that were scoped but never instantiated have no solver
		// solution. They can provide a declaration, but not a type.
		checked := make(map[Span]string)
		for _, solved := range solution.Solutions {
			span, ok := t.uses[solved.Expr]
			if !ok {
				continue
			}
			previous, seen := checked[span]
			if seen && previous == "" {
				continue // once unknown or conflicting, it stays so
			}
			typ := ""
			if solved.Type != nil && !solved.Type.HasUni() {
				typ = solved.Type.String()
			}
			if seen && previous != typ {
				typ = ""
			}
			checked[span] = typ
		}
		for span, typ := range checked {
			group := groups[span]
			group.reference.Type = typ
			groups[span] = group
		}
	}

	result := &Result{
		declarations:  make(map[Span]int),
		uses:          make(map[string][]occurrence),
		sources:       t.sources,
		systemImports: t.registry.imports,
	}
	for _, decl := range t.declarations {
		if decl.span.Path == "" {
			continue
		}
		// Copies of one written declaration share the same name span. Keep
		// the earliest token start when some copies locate only the name.
		if start, exists := result.declarations[decl.span]; !exists || decl.tokenStart < start {
			result.declarations[decl.span] = decl.tokenStart
		}
	}
	for span, group := range groups {
		result.uses[span.Path] = append(result.uses[span.Path], occurrence{
			start: span.Start, end: span.End, reference: group.reference, ambiguous: group.ambiguous, scopeID: group.scopeID,
		})
	}
	for _, uses := range result.uses {
		sort.Slice(uses, func(i, j int) bool { return uses[i].start < uses[j].start })
	}
	if t.document != nil {
		t.document.index(result)
	}
	return result
}

// matchesUse verifies the compiler's span against the written variable. Plain
// lexer tokens allow spaces and tabs between '$', identifiers, and dots.
// Interpolation holes already point at the bare name in the original string.
func matchesUse(text, name string) bool {
	if text == name {
		return true
	}
	text, ok := strings.CutPrefix(text, "$")
	if !ok {
		return false
	}
	for {
		part, rest, dotted := strings.Cut(name, interfaces.ModuleSep)
		text, ok = strings.CutPrefix(strings.TrimLeft(text, " \t"), part)
		if !ok || !dotted {
			return ok && text == ""
		}
		text, ok = strings.CutPrefix(strings.TrimLeft(text, " \t"), interfaces.ModuleSep)
		if !ok {
			return false
		}
		name = rest
	}
}

func identifierByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '_'
}

type source struct {
	text  string
	lines []int // lazily built offsets of line starts
}

// offset converts the compiler's zero-based row and rune column into a byte
// offset, without treating a Unicode character as multiple columns.
func (s *source) offset(row, col int) (int, bool) {
	if s.lines == nil {
		s.lines = append(s.lines, 0)
		for start := 0; start < len(s.text); {
			i := strings.IndexByte(s.text[start:], '\n')
			if i < 0 {
				break
			}
			start += i + 1
			s.lines = append(s.lines, start)
		}
	}
	if row < 0 || row >= len(s.lines) || col < 0 {
		return 0, false
	}
	start := s.lines[row]
	end := len(s.text)
	if row+1 < len(s.lines) {
		end = s.lines[row+1] - 1
	}
	line := s.text[start:end]
	for i := range line {
		if col == 0 {
			return start + i, true
		}
		col--
	}
	return end, col == 0
}
