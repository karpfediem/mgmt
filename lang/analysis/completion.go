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
	"io"
	"path/filepath"
	"strings"

	"github.com/purpleidea/mgmt/lang"
	"github.com/purpleidea/mgmt/lang/ast"
	"github.com/purpleidea/mgmt/lang/inputs"
	"github.com/purpleidea/mgmt/lang/interfaces"
	"github.com/purpleidea/mgmt/lang/interpolate"
	"github.com/purpleidea/mgmt/lang/parser"
	"github.com/purpleidea/mgmt/pgraph"
	"github.com/purpleidea/mgmt/util"
)

// CompletionImportScope returns the compiler-visible exports of an import on
// the supplied snapshot. Resolve independently from the edited program: an
// unfinished expression or a different missing import must not block this one.
// metadataPath is empty unless entry is the main file of that metadata input.
func (s *WorkspaceSnapshot) CompletionImportScope(ctx context.Context, entry, metadataPath, name string) (variables, functions, classes []string) {
	exports := s.completionImports(ctx, entry, metadataPath, name, false)
	return exports.Variables, exports.Functions, exports.Classes
}

// CompletionClassDeclaration identifies a project class in a captured input.
type CompletionClassDeclaration struct {
	Span Span
	Text string
}

// CompletionImportExports contains the scoped names of one import and the
// source declarations of any project classes requested by the caller.
type CompletionImportExports struct {
	Variables, Functions, Classes []string
	ClassDeclarations             map[string]CompletionClassDeclaration
	Resolved                      bool // the requested import was successfully scoped
}

// CompletionImportScopeWithClasses also indexes class declarations from the
// guarded compiler snapshot. Embedded sources are not reported as project files.
func (s *WorkspaceSnapshot) CompletionImportScopeWithClasses(ctx context.Context, entry, metadataPath, name string) CompletionImportExports {
	return s.completionImports(ctx, entry, metadataPath, name, true)
}

func (s *WorkspaceSnapshot) completionImports(ctx context.Context, entry, metadataPath, name string, classDocs bool) CompletionImportExports {
	if ctx.Err() != nil {
		return CompletionImportExports{}
	}
	imports := s.imports
	if imports != nil && len(imports.CheckoutRoots) != 0 {
		scoped := imports.ForEntry(entry)
		imports = &scoped
	}
	workspace := &workspaceFS{
		rootPath: s.root,
		overlays: s.files,
		blocked:  s.blocked,
		dirs:     s.dirs,
		imports:  imports,
		sources:  make(map[string]*source),
	}
	fs := util.NewIOFs(workspace)
	data := &interfaces.Data{
		Fs:              fs,
		FsURI:           fs.URI(),
		Base:            filepath.Dir(entry) + "/",
		Metadata:        &interfaces.Metadata{Main: filepath.Base(entry)},
		Modules:         filepath.Join(s.root, interfaces.ModuleDirectory) + "/",
		ResolveImport:   imports.resolver(fs),
		StrInterpolater: interpolate.StrInterpolate,
		StaticOnly:      true,
		Logf:            func(string, ...interface{}) {},
		LexParser: func(reader io.Reader) (interfaces.Stmt, error) {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			return parser.LexParse(io.MultiReader(reader, strings.NewReader("\n")))
		},
	}
	if metadataPath != "" {
		input, err := inputs.ParseFileInput(metadataPath, fs)
		if err != nil {
			return CompletionImportExports{}
		}
		data.Base, data.Metadata, data.Files = input.Base, input.Metadata, input.Files
	}
	graph, err := pgraph.NewGraph("completionImports")
	if err != nil {
		return CompletionImportExports{}
	}
	data.Imports = &pgraph.SelfVertex{Graph: graph}
	graph.AddVertex(data.Imports)
	const alias = "completion"
	program := &ast.StmtProg{Body: []interfaces.Stmt{&ast.StmtImport{Name: name, Alias: alias}}}
	scoped, err := lang.ScopeProgram(program, data, "")
	if err != nil {
		return CompletionImportExports{}
	}
	prog := scoped.(*ast.StmtProg)
	exports := CompletionImportExports{Resolved: true}
	exports.Variables, exports.Functions, exports.Classes = prog.ImportedNames(alias)
	if classDocs && len(exports.Classes) > 0 {
		trace := bindingTrace{fs: fs, sources: workspace.sources}
		for _, name := range exports.Classes {
			area := prog.ImportedClassLocation(alias, name)
			if file, path, start, ok := trace.start(area); ok {
				end, ok := file.offset(area.End())
				if !ok || end <= start {
					continue
				}
				if exports.ClassDeclarations == nil {
					exports.ClassDeclarations = make(map[string]CompletionClassDeclaration)
				}
				exports.ClassDeclarations[name] = CompletionClassDeclaration{
					Span: Span{Path: path, Start: start, End: end},
					Text: file.text,
				}
			}
		}
	}
	return exports
}
