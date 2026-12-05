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


package analysis

import (
	"context"
	"iter"
	"path/filepath"
	"sort"
	"strings"

	"github.com/purpleidea/mgmt/lang/interfaces"
)

// DocumentBindings scopes an entry without type inference and also retains
// identities for import namespaces and targets without a written declaration.
func (s *WorkspaceSnapshot) DocumentBindings(ctx context.Context, entry string) (*Result, error) {
	return s.analyze(ctx, entry, nil, documentBindings)
}

// DocumentOccurrences reports the declaration and uses of the selected binding
// in path alone, in source order. The second value is true for a declaration.
// A qualified use selects either its import namespace or its final member.
// Use WorkspaceSnapshot.DocumentBindings to include namespaces and other
// bindings that have no written declaration.
func (r *Result) DocumentOccurrences(path string, byteOffset int) iter.Seq2[Span, bool] {
	path = filepath.Clean(path)
	namespaces := r.namespaces[path]
	if use, found := occurrenceAt(namespaces, byteOffset, true); found {
		target := use.reference.Declaration
		_, written := r.namespaceDecls[target]
		return documentOccurrences(path, namespaces, target, 0, written, "")
	}
	for decl := range r.namespaceDecls {
		if decl.Path == path && decl.Start <= byteOffset && byteOffset <= decl.End {
			return documentOccurrences(path, namespaces, decl, 0, true, "")
		}
	}

	var target Span
	var scopeID int
	text, _ := r.Source(path)
	if use, found := occurrenceAt(r.uses[path], byteOffset, true); found {
		if byteOffset >= memberStart(text, use) {
			target, scopeID = use.reference.Declaration, use.scopeID
		}
	} else {
		for decl, start := range r.declarations {
			if decl.Path == path && start <= byteOffset && byteOffset <= decl.End {
				target = decl
				break
			}
		}
	}
	_, written := r.declarations[target]
	return documentOccurrences(path, r.uses[path], target, scopeID, written, text)
}

func documentOccurrences(path string, uses []occurrence, target Span, scopeID int, written bool, text string) iter.Seq2[Span, bool] {
	return func(yield func(Span, bool) bool) {
		if target.Path == "" && scopeID == 0 {
			return
		}
		decl := written && target.Path == path
		for _, use := range uses {
			if use.reference.Declaration != target || use.scopeID != scopeID {
				continue
			}
			if decl && target.Start < use.start {
				if !yield(target, true) {
					return
				}
				decl = false
			}
			start := use.start
			if text != "" {
				start = memberStart(text, use)
			}
			if !yield(Span{Path: path, Start: start, End: use.end}, false) {
				return
			}
		}
		if decl {
			yield(target, true)
		}
	}
}

func memberStart(text string, use occurrence) int {
	word := text[use.start:use.end]
	if dot := strings.LastIndex(word, interfaces.ModuleSep); dot >= 0 {
		return use.end - len(strings.TrimLeft(word[dot+len(interfaces.ModuleSep):], " \t"))
	}
	return use.start
}

type documentTrace struct {
	origins      map[*interfaces.ImportOrigin]Span
	uses         map[Span]Span // written qualifier to its import statement or alias
	declarations map[Span]struct{}
}

func newDocumentTrace() *documentTrace {
	return &documentTrace{
		origins: make(map[*interfaces.ImportOrigin]Span), uses: make(map[Span]Span),
		declarations: make(map[Span]struct{}),
	}
}

func (t *bindingTrace) importReference(origin *interfaces.ImportOrigin, use *interfaces.Textarea) {
	d := t.document
	if use == nil {
		file, path, start, ok := t.start(origin.Location)
		if !ok {
			return
		}
		end, ok := file.offset(origin.Location.End())
		if !ok || end <= start {
			return
		}
		if origin.Explicit {
			if !strings.HasSuffix(file.text[start:end], origin.Alias) {
				return
			}
			start = end - len(origin.Alias)
			d.declarations[Span{Path: path, Start: start, End: end}] = struct{}{}
		}
		d.origins[origin] = Span{Path: path, Start: start, End: end}
		return
	}

	file, path, start, ok := t.start(use)
	if !ok {
		return
	}
	end, ok := file.offset(use.End())
	if !ok || end <= start {
		return
	}
	written := strings.TrimLeft(strings.TrimPrefix(file.text[start:end], "$"), " \t")
	rest, ok := strings.CutPrefix(written, origin.Alias)
	if !ok || !strings.HasPrefix(strings.TrimLeft(rest, " \t"), interfaces.ModuleSep) {
		return
	}
	start = end - len(written)
	span := Span{Path: path, Start: start, End: start + len(origin.Alias)}
	target := d.origins[origin]
	if previous, seen := d.uses[span]; seen && previous != target {
		target = Span{} // different compiler copies disagreed about the namespace
	}
	d.uses[span] = target
}

func (d *documentTrace) index(result *Result) {
	result.namespaceDecls = d.declarations
	if len(d.uses) == 0 {
		return
	}
	result.namespaces = make(map[string][]occurrence)
	for span, target := range d.uses {
		result.namespaces[span.Path] = append(result.namespaces[span.Path], occurrence{
			start: span.Start, end: span.End, reference: Reference{Declaration: target},
		})
	}
	for _, uses := range result.namespaces {
		sort.Slice(uses, func(i, j int) bool { return uses[i].start < uses[j].start })
	}
}
