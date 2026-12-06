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
// you additional permission to update this
// additional permission.
//
// SPDX-License-Identifier: GPL-3.0-or-later

package analysis

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/purpleidea/mgmt/engine"
	"github.com/purpleidea/mgmt/lang/ast"
	"github.com/purpleidea/mgmt/lang/interfaces"
	"github.com/purpleidea/mgmt/util"
)

// Diagnostic describes a compiler failure or an advisory check. ImportSpans
// are the import sites leading to Span, ordered from the entry towards the
// failing input. Related contains any other source locations explaining it.
type Diagnostic struct {
	Span                Span
	Message             string
	Warning             bool
	ImportSpans         []Span
	Related             []Span
	MissingRemoteModule *MissingRemoteModuleError // only at the actual failing import
}

// Diagnostics checks an entry and its imports in the snapshot without
// executing the program. It reports the first compiler failure or, for
// successfully typed programs, advisory predictions from static checks. A
// canceled request or an entry outside the snapshot returns no diagnostics.
func (s *WorkspaceSnapshot) Diagnostics(ctx context.Context, entry string) []Diagnostic {
	if ctx.Err() != nil {
		return nil
	}
	workspace, err := s.workspace(entry)
	if err != nil {
		return nil
	}
	fs := util.NewIOFs(workspace)
	frontend, err := compile(ctx, entry, fs, workspace.sources, workspace.modulesPath(), workspace.imports, nil, time.Time{}, diagnosticsOnly)
	if ctx.Err() != nil {
		return nil
	}
	if err != nil {
		return []Diagnostic{compilerDiagnostic(entry, fs, workspace.sources, err)}
	}

	warnings, err := ast.CheckStaticTypes(ctx, frontend.scoped)
	if err != nil {
		return nil
	}
	graphWarning := validateStaticGraph(ctx, frontend.scoped)
	if ctx.Err() != nil {
		return nil
	}
	if graphWarning != nil {
		warnings = append(warnings, graphWarning)
	}
	var diagnostics []Diagnostic
	for _, warning := range warnings {
		diagnostic := compilerDiagnostic(entry, fs, workspace.sources, warning)
		diagnostic.Warning = true
		diagnostics = append(diagnostics, diagnostic)
	}
	return diagnostics
}

func compilerDiagnostic(entry string, fs engine.Fs, sources map[string]*source, err error) Diagnostic {
	diagnostic := Diagnostic{Span: Span{Path: entry}}
	// The frontend annotates failures as they propagate. Prefer the innermost
	// usable location; an outer location may only be the importer or statement.
	var innermost *interfaces.SourceError
	var exactPrimary bool
	for cause := err; cause != nil; cause = errors.Unwrap(cause) {
		located, ok := cause.(*interfaces.SourceError)
		if !ok {
			continue
		}
		for area := located.Locations[0]; area != nil; area = area.SourceFile().ImportedAt {
			if span, ok := compilerSpan(fs, sources, area); ok {
				diagnostic.Span = span
				innermost = located
				exactPrimary = area == located.Locations[0]
				break
			}
		}
	}
	if innermost == nil {
		diagnostic.Message = err.Error()
		return diagnostic
	}
	diagnostic.Message = innermost.Err.Error()
	if exactPrimary {
		// The resolver error is attached directly to the import that failed,
		// not to the outer imports that wrap it as the failure propagates.
		diagnostic.MissingRemoteModule, _ = innermost.Err.(*MissingRemoteModuleError)
	}
	for area := innermost.Locations[0].SourceFile().ImportedAt; area != nil; area = area.SourceFile().ImportedAt {
		if span, ok := compilerSpan(fs, sources, area); ok && span != diagnostic.Span {
			diagnostic.ImportSpans = append(diagnostic.ImportSpans, span)
		}
	}
	slices.Reverse(diagnostic.ImportSpans)
	for _, area := range innermost.Locations[1:] {
		if span, ok := compilerSpan(fs, sources, area); ok && span != diagnostic.Span && !slices.Contains(diagnostic.Related, span) {
			diagnostic.Related = append(diagnostic.Related, span)
		}
	}
	return diagnostic
}

func compilerSpan(fs engine.Fs, sources map[string]*source, area *interfaces.Textarea) (Span, bool) {
	origin := area.SourceFile()
	if origin.FS != fs {
		return Span{}, false
	}
	path := filepath.Clean(origin.Path)
	file, ok := sources[path]
	if !ok {
		return Span{}, false
	}
	row, col := area.Pos()
	start, ok := file.offset(row, col)
	if !ok {
		// The parser may point at EOF past the synthetic final newline.
		if row >= len(file.lines) && col == 0 {
			end := len(file.text)
			return Span{Path: path, Start: end, End: end}, true
		}
		return Span{}, false
	}
	end, ok := file.offset(area.End())
	if !ok || end < start {
		_, size := utf8.DecodeRuneInString(file.text[start:])
		end = start + size
	}
	return Span{Path: path, Start: start, End: end}, true
}
