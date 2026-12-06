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
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"net/url"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/purpleidea/mgmt/lang/analysis"
	"github.com/purpleidea/mgmt/lang/interfaces"
	"github.com/purpleidea/mgmt/lang/parser"
)

type position struct {
	Line      int `json:"line"`
	Character int `json:"character"`
}

type sourceRange struct {
	Start position `json:"start"`
	End   position `json:"end"`
}

const missingRemoteModuleCode = "mcl.missingRemoteModule"

type diagnosticData struct {
	Import string `json:"import"`
}

type diagnostic struct {
	Range              sourceRange                    `json:"range"`
	Severity           int                            `json:"severity"`
	Source             string                         `json:"source"`
	Message            string                         `json:"message"`
	Code               string                         `json:"code,omitempty"`
	Data               diagnosticData                 `json:"data,omitzero"`
	RelatedInformation []diagnosticRelatedInformation `json:"relatedInformation,omitempty"`
}

type diagnosticRelatedInformation struct {
	Location location `json:"location"`
	Message  string   `json:"message"`
}

// Each open requester contributes diagnostics to its own buffer and to the
// source files the compiler blames. Keep the inputs probed, including missing
// paths, so adding a buffer can repair a previously unresolved import.
type diagnosticCheck struct {
	inputs       map[string]struct{}
	reports      map[string][]diagnostic
	source       string
	dependencies []string // open dependencies validated in this program's context
}

type diagnosticProgram struct {
	root, entry string
}

const watchedFilesMethod = "workspace/didChangeWatchedFiles"

type fileWatchRegistration struct {
	ID     string `json:"id"`
	Method string `json:"method"`
	RegisterOptions struct {
		Watchers [3]fileWatcher `json:"watchers"`
	} `json:"registerOptions"`
}

type fileWatcher struct {
	GlobPattern any `json:"globPattern"` // string or LSP RelativePattern
}

type relativeWatchPattern struct {
	BaseURI string `json:"baseUri"`
	Pattern string `json:"pattern"`
}

func (s *server) registerFileWatch(id, baseURI string) error {
	registration := fileWatchRegistration{ID: id, Method: watchedFilesMethod}
	for i, glob := range [...]string{"**/*.mcl", "**/" + interfaces.MetadataFilename, checkoutStateGlob} {
		var pattern any = glob
		if baseURI != "" {
			pattern = relativeWatchPattern{BaseURI: baseURI, Pattern: glob}
		}
		registration.RegisterOptions.Watchers[i] = fileWatcher{GlobPattern: pattern}
	}
	type params struct {
		Registrations [1]fileWatchRegistration `json:"registrations"`
	}
	return writeFrame(s.out, struct {
		JSONRPC string `json:"jsonrpc"`
		ID      string `json:"id"`
		Method  string `json:"method"`
		Params  params `json:"params"`
	}{jsonRPCVersion, id, "client/registerCapability", params{[1]fileWatchRegistration{registration}}})
}

func (s *server) initializeWatchers() error {
	if !s.watchWorkspaceFiles || s.watchersInitialized {
		return nil
	}
	s.watchersInitialized = true
	workspaceWatched := len(s.roots) != 0 && !slices.ContainsFunc(s.roots, func(root string) bool {
		return filepath.Dir(root) == root // never watch a volume root
	})
	if workspaceWatched {
		if err := s.registerFileWatch("mgmt-workspace-inputs", ""); err != nil {
			return err
		}
	}
	if s.modulePath == "" || !s.watchRelativeFiles {
		return nil
	}
	if workspaceWatched && slices.ContainsFunc(s.roots, func(root string) bool {
		return root == s.modulePath || workspacePathWithin(root, s.modulePath)
	}) {
		return nil // the workspace watcher already covers this subtree
	}
	baseURI := (&url.URL{Scheme: "file", Path: filepath.ToSlash(s.modulePath)}).String()
	return s.registerFileWatch("mgmt-module-inputs", baseURI)
}

func (c diagnosticCheck) affected(changed map[string]struct{}) bool {
	if len(changed) > len(c.inputs) {
		changed, c.inputs = c.inputs, changed
	}
	for path := range changed {
		if _, ok := c.inputs[path]; ok {
			return true
		}
	}
	return false
}

func (s *server) refreshDiagnostics(ctx context.Context, preferred string, changed map[string]struct{}) error {
	var programs map[diagnosticProgram][]analysis.Diagnostic
	for uri, doc := range s.documents {
		_, modified := changed[doc.path]
		if changed != nil && uri != preferred && !modified && !doc.diagnostics.affected(changed) {
			continue
		}
		doc.diagnostics = diagnosticCheck{}
		if len(doc.syntax) == 0 {
			if programs == nil {
				programs = make(map[diagnosticProgram][]analysis.Diagnostic)
			}
			doc.diagnostics = s.compileDiagnostics(ctx, doc.path, programs)
		}
		s.documents[uri] = doc
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	// Replacing a requester's contribution can also clear errors in the
	// imported document. Never carry a range from one buffer into another.
	var validated map[string]bool
	for _, doc := range s.documents {
		for _, path := range doc.diagnostics.dependencies {
			if validated == nil {
				validated = make(map[string]bool)
			}
			validated[path] = true
		}
	}
	var reports map[string][]diagnostic
	for _, doc := range s.documents {
		if validated[doc.path] || validated[doc.diagnostics.source] {
			// A dependency may rely on its importer's module paths and
			// types. A successful owning program supersedes a check of
			// that dependency as an isolated entry.
			continue
		}
		for path, diagnostics := range doc.diagnostics.reports {
			if reports == nil {
				reports = make(map[string][]diagnostic)
			}
			reports[path] = append(reports[path], diagnostics...)
		}
	}
	var updates []string
	overlays := s.snapshot()
	for uri, doc := range s.documents {
		diagnostics := doc.syntax // direct syntax takes precedence over all contexts
		if len(diagnostics) == 0 && !overlays.ambiguous[doc.path] {
			diagnostics = reports[doc.path]
			slices.SortFunc(diagnostics, compareDiagnostics)
			diagnostics = slices.CompactFunc(diagnostics, sameDiagnostic)
		}
		if uri != preferred && slices.EqualFunc(doc.published, diagnostics, sameDiagnostic) {
			continue
		}
		doc.published = diagnostics
		s.documents[uri] = doc
		if uri != preferred {
			updates = append(updates, uri)
		}
	}
	if preferred != "" {
		doc := s.documents[preferred]
		if err := s.publish(preferred, &doc.version, doc.published); err != nil {
			return err
		}
	}
	slices.Sort(updates)
	for _, uri := range updates {
		doc := s.documents[uri]
		if err := s.publish(uri, &doc.version, doc.published); err != nil {
			return err
		}
	}
	return nil
}

func (s *server) compileDiagnostics(ctx context.Context, filename string, programs map[diagnosticProgram][]analysis.Diagnostic) diagnosticCheck {
	var check diagnosticCheck
	overlays := s.snapshot()
	if overlays.ambiguous[filename] {
		return check
	}
	g := s.forwardWorkspaceWithIndex(ctx, &s.diagnosticInputs, filename)
	if g == nil {
		return check
	}
	defer g.close()
	entry := g.metadataEntry(filename)
	if program := g.visit(entry, nil, 0); program != nil {
		check.source = program.source
	}
	s.diagnosticInputs.saved, s.diagnosticInputs.open = g.saved, g.open
	check.inputs = make(map[string]struct{}, len(g.parsed)+len(g.checkoutInputs))
	for path := range g.parsed {
		check.inputs[path] = struct{}{}
	}
	for path := range g.checkoutInputs {
		check.inputs[path] = struct{}{}
	}
	if _, ok := g.sources[entry]; !ok || g.incomplete || ctx.Err() != nil {
		return check
	}
	program := diagnosticProgram{g.rootPath, entry}
	diagnostics, ok := programs[program]
	if !ok {
		compiler := g.compiler()
		diagnostics = compiler.Diagnostics(ctx, entry)
		programs[program] = diagnostics
	}
	if check.source != "" && !slices.ContainsFunc(diagnostics, func(d analysis.Diagnostic) bool { return !d.Warning }) {
		for key, input := range g.states {
			if key.input == entry || input.source == check.source {
				continue
			}
			if _, open := overlays.files[input.source]; open {
				check.dependencies = append(check.dependencies, input.source)
			}
			if key.input != input.source {
				if _, open := overlays.files[key.input]; open {
					check.dependencies = append(check.dependencies, key.input)
				}
			}
		}
	}
	for _, d := range diagnostics {
		check.addCompilerDiagnostic(g, overlays, d, s.diagnosticRelated)
	}
	return check
}

func (c *diagnosticCheck) addCompilerDiagnostic(g *workspaceGraph, overlays *referenceSnapshot, d analysis.Diagnostic, withRelated bool) {
	sources := g.sources
	primary, hasPrimary := diagnosticRange(sources, d.Span)
	diag := diagnostic{Range: primary, Severity: 1, Source: "mgmt", Message: d.Message}
	if d.Warning {
		diag.Severity = 2
	}
	if missing := d.MissingRemoteModule; missing != nil {
		// A snapshot can omit files it never inspected. Only offer the
		// download for metadata checked and found absent by guarded discovery.
		if file, probed := g.parsed[missing.MetadataPath]; probed && file == nil && !g.blocked[missing.MetadataPath] {
			diag.Code = missingRemoteModuleCode
			diag.Data.Import = missing.Import
		}
	}
	if withRelated {
		for _, span := range d.Related {
			if r, ok := diagnosticRange(sources, span); ok {
				diag.RelatedInformation = append(diag.RelatedInformation, diagnosticRelatedInformation{
					Location: diagnosticLocation(overlays, span.Path, r),
					Message:  "Related compiler location",
				})
			}
		}
	}
	if _, open := overlays.files[d.Span.Path]; open && hasPrimary {
		c.report(d.Span.Path, diag)
	}
	var anchorRelated []diagnosticRelatedInformation
	for _, span := range d.ImportSpans {
		if _, open := overlays.files[span.Path]; !open || span.Path == d.Span.Path {
			continue
		}
		r, ok := diagnosticRange(sources, span)
		if !ok {
			continue
		}
		if withRelated && hasPrimary && anchorRelated == nil {
			anchorRelated = append([]diagnosticRelatedInformation{{
				Location: diagnosticLocation(overlays, d.Span.Path, primary),
				Message:  "Diagnostic in imported file",
			}}, diag.RelatedInformation...)
		}
		c.report(span.Path, diagnostic{
			Range: r, Severity: diag.Severity, Source: diag.Source, Message: diag.Message, RelatedInformation: anchorRelated,
		})
	}
}

func diagnosticRange(sources map[string]string, span analysis.Span) (sourceRange, bool) {
	text, ok := sources[span.Path]
	if !ok || span.Start < 0 || span.End < span.Start || span.End > len(text) {
		return sourceRange{}, false
	}
	return locationAt("", text, span, 0, position{}).Range, true
}

func diagnosticLocation(overlays *referenceSnapshot, path string, r sourceRange) location {
	uri := overlays.uris[path]
	if uri == "" {
		uri = (&url.URL{Scheme: "file", Path: path}).String()
	}
	return location{URI: uri, Range: r}
}

func (c *diagnosticCheck) report(path string, d diagnostic) {
	if c.reports == nil {
		c.reports = make(map[string][]diagnostic)
	}
	c.reports[path] = append(c.reports[path], d)
}

func compareRanges(a, b sourceRange) int {
	if c := cmp.Compare(a.Start.Line, b.Start.Line); c != 0 {
		return c
	}
	if c := cmp.Compare(a.Start.Character, b.Start.Character); c != 0 {
		return c
	}
	if c := cmp.Compare(a.End.Line, b.End.Line); c != 0 {
		return c
	}
	return cmp.Compare(a.End.Character, b.End.Character)
}

func compareDiagnostics(a, b diagnostic) int {
	if c := compareRanges(a.Range, b.Range); c != 0 {
		return c
	}
	if c := cmp.Compare(a.Message, b.Message); c != 0 {
		return c
	}
	if c := cmp.Compare(a.Severity, b.Severity); c != 0 {
		return c
	}
	if c := cmp.Compare(a.Code, b.Code); c != 0 {
		return c
	}
	if c := cmp.Compare(a.Data.Import, b.Data.Import); c != 0 {
		return c
	}
	return slices.CompareFunc(a.RelatedInformation, b.RelatedInformation, func(a, b diagnosticRelatedInformation) int {
		if c := cmp.Compare(a.Location.URI, b.Location.URI); c != 0 {
			return c
		}
		if c := compareRanges(a.Location.Range, b.Location.Range); c != 0 {
			return c
		}
		return cmp.Compare(a.Message, b.Message)
	})
}

func sameDiagnostic(a, b diagnostic) bool {
	return a.Range == b.Range && a.Severity == b.Severity && a.Source == b.Source && a.Message == b.Message &&
		a.Code == b.Code && a.Data == b.Data &&
		slices.Equal(a.RelatedInformation, b.RelatedInformation)
}

func analyzeInput(filename, text string, semantic bool) ([]diagnostic, []parser.TokenSpan, []parser.ResourceMetaSpan) {
	if path.Base(filename) == interfaces.MetadataFilename {
		return nil, nil, nil // YAML is a compiler input, not an MCL source buffer.
	}
	tokens, metaFields, err := parseDocument(text, semantic)
	if err == nil {
		return nil, tokens, metaFields
	}

	var d diagnostic
	d.Source = "mgmt"
	d.Severity = 1 // DiagnosticSeverity.Error.
	var parseErr *parser.LexParseErr
	if !errors.As(err, &parseErr) {
		d.Message = err.Error()
		return []diagnostic{d}, tokens, metaFields
	}
	row, col := parseErr.ErrorPos()
	if parseErr.Err == parser.ErrParseError && strings.HasPrefix(parseErr.Str, "syntax error: unexpected $end") {
		// Nex drops the final frame's coordinates before yacc reports EOF.
		// Use the original document's end, not the parser's synthetic LF.
		row = math.MaxInt
	}
	d.Range = parserRange(text, row, col)
	if len(parseErr.Str) > 1024 {
		// Some lexer errors include the offending token, which can fill
		// the entire document (for instance an overflowing integer).
		d.Message = parseErr.Err.Error()
	} else {
		d.Message = parseErr.Error()
	}
	return []diagnostic{d}, tokens, metaFields
}

func parseDocument(text string, semantic bool) (tokens []parser.TokenSpan, metaFields []parser.ResourceMetaSpan, err error) {
	// Keep an unexpected parser panic from taking down the editor session.
	// This recovery surrounds only the upstream parser invocation.
	defer func() {
		if failure := recover(); failure != nil {
			err = fmt.Errorf("MCL parser failed: %v", failure)
		}
	}()

	// No runtime initialization, import resolution, or file I/O is needed.
	return parser.LexParseEditorSpans(text, semantic)
}

// parserRange converts nex's LF-delimited, rune-based coordinates to LSP's
// UTF-16 positions. The parser supplies a point, so highlight the rune at that
// point, or use an empty range at a line ending or EOF. Keep the document's
// original line endings so carriage returns rejected by MCL are diagnosed.
func parserRange(text string, targetRow, targetCol int) sourceRange {
	var pos position
	row, col := 0, 0
	for offset, r := range text {
		if row == targetRow && (col >= targetCol || r == '\n') {
			end := pos
			if r != '\r' && r != '\n' {
				end.Character += utf16Width(r)
			}
			return sourceRange{Start: pos, End: end}
		}
		switch r {
		case '\n':
			row++
			col = 0
			pos = position{Line: pos.Line + 1}
		case '\r':
			col++
			if offset+1 == len(text) || text[offset+1] != '\n' {
				pos = position{Line: pos.Line + 1}
			}
		default:
			col++
			pos.Character += utf16Width(r)
		}
	}
	return sourceRange{Start: pos, End: pos}
}

func utf16Width(r rune) int {
	if r > '\uffff' {
		return 2
	}
	return 1
}
