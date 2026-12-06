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
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"path/filepath"
	"strings"

	"github.com/purpleidea/mgmt/engine"
	"github.com/purpleidea/mgmt/lang/interfaces"
)

// WorkspaceImports is the immutable import policy shared by guarded discovery
// and compilation of its captured sources. The nearest workspace or module
// root sets the local import boundary regardless of which projects are
// inventoried. ModulePath replaces each workspace's default module directory
// without overriding metadata's own module paths.
type WorkspaceImports struct {
	WorkspaceRoots []string
	ModulePath     string
	OverlayRoots   []string // editor buffers only; never disk authorities
}

// Boundary returns the most specific applicable local import boundary.
func (p WorkspaceImports) Boundary(base string) string {
	base = filepath.Clean(base)
	if root := p.diskBoundary(base); root != "" {
		return root
	}
	return p.overlayBoundary(base)
}

func (p WorkspaceImports) diskBoundary(base string) string {
	best := ""
	if containsDirectory(p.ModulePath, base) {
		best = p.ModulePath
	}
	for _, root := range p.WorkspaceRoots {
		if len(root) > len(best) && containsDirectory(root, base) {
			best = root
		}
	}
	return best
}

func (p WorkspaceImports) overlayBoundary(base string) string {
	var best string
	for _, root := range p.OverlayRoots {
		if containsDirectory(root, base) && len(root) > len(best) {
			best = root
		}
	}
	return best
}

func containsDirectory(root, dir string) bool {
	if dir == root {
		return true
	}
	rest, found := strings.CutPrefix(dir, root)
	return found && len(root) > 0 && len(rest) > 0 &&
		(root[len(root)-1] == filepath.Separator || rest[0] == filepath.Separator)
}

// AllowsRelative checks a relative path from base without letting a parent
// component leave the authority and then re-enter it through lexical cleaning.
func (p WorkspaceImports) AllowsRelative(base, name string) bool {
	base = filepath.Clean(base)
	disk := p.diskBoundary(base)
	root := disk
	if root == "" {
		root = p.overlayBoundary(base)
	}
	if root == "" || filepath.IsAbs(name) || strings.ContainsRune(name, 0) {
		return false
	}
	dir := base
	down := false
	for part := range strings.SplitSeq(name, string(filepath.Separator)) {
		switch part {
		case "", ".":
		case "..":
			if dir == root || down {
				return false
			}
			dir = filepath.Dir(dir)
		default:
			down = true
		}
	}
	// A loose buffer can name only other overlays relative to itself. Disk
	// modules are still reachable separately through their configured roots.
	return disk != "" || p.diskBoundary(filepath.Join(base, name)) == ""
}

func (p WorkspaceImports) modulePath(base string) string {
	if p.ModulePath != "" {
		return p.ModulePath
	}
	if root := p.diskBoundary(filepath.Clean(base)); root != "" {
		return filepath.Join(root, interfaces.ModuleDirectory)
	}
	return ""
}

// Resolve selects an import with the native metadata search order followed by
// the selected module directory. exists must also report blocked files
// as present; an unreadable higher-priority module must not select another.
func (p WorkspaceImports) Resolve(base string, metadata *interfaces.Metadata, imp *interfaces.ImportData, exists func(string) bool) (string, error) {
	if imp.IsLocal {
		return p.resolveLocal(base, metadata, imp, exists)
	}
	name, _, err := p.resolveRemote(base, metadata, imp, exists)
	return name, err
}

// resolveRemote also returns the missing stage candidate if all searched
// metadata paths were absent. Keep the usual first-candidate fallback for
// callers that only need the resolved filename.
func (p WorkspaceImports) resolveRemote(base string, metadata *interfaces.Metadata, imp *interfaces.ImportData, exists func(string) bool) (filename, missingStage string, err error) {
	stage := p.modulePath(base)
	if !filepath.IsLocal(imp.Path) {
		return "", "", fmt.Errorf("module import %q escapes its module root", imp.Name)
	}
	paths, err := interfaces.FindModuleSearchPathList(metadata, base, stage)
	if err != nil {
		return "", "", err
	}
	name := filepath.Join(imp.Path, interfaces.MetadataFilename)
	var fallback string
	for _, dir := range paths {
		// Metadata may specify an overlay-only directory whose descendant
		// happens to be a disk workspace. Check the full candidate too.
		if !p.AllowsRelative(dir, name) {
			continue
		}
		candidate := filepath.Join(dir, name)
		if exists(candidate) {
			return candidate, "", nil
		}
		if fallback == "" {
			fallback = candidate
		}
		if dir == stage {
			missingStage = candidate
		}
	}
	if fallback == "" {
		return "", "", fmt.Errorf("module import %q escapes its workspace or module root", imp.Name)
	}
	return fallback, missingStage, nil
}

func (p WorkspaceImports) resolveLocal(base string, metadata *interfaces.Metadata, imp *interfaces.ImportData, exists func(string) bool) (string, error) {
	name := imp.Path
	if imp.IsSystem {
		// Directory-shaped editor imports also support the short form
		// "namespace/module". Plain names remain native system modules.
		if !strings.ContainsRune(imp.Name, '/') {
			return "", nil
		}
		parsed, err := url.Parse(imp.Name)
		if err != nil {
			return "", err
		}
		name = parsed.Path
	}
	dir := filepath.Dir(filepath.Join(base, metadata.Main))
	local := p.AllowsRelative(dir, name)
	probe := func(root string) string {
		target := filepath.Join(root, name)
		if !imp.IsFile {
			for _, child := range []string{interfaces.MetadataFilename, interfaces.MainFilename} {
				if candidate := filepath.Join(target, child); exists(candidate) {
					return candidate
				}
			}
			if !imp.IsSystem {
				return ""
			}
			target += interfaces.DotFileNameExtension
		}
		if exists(target) {
			return target
		}
		return ""
	}
	if local {
		if target := probe(dir); target != "" {
			return target, nil
		}
	}
	// Only the editor's namespace/module shorthand consults the module path.
	// Native local files and directories are always relative to their importer.
	if imp.IsSystem && filepath.IsLocal(name) && !strings.ContainsRune(name, 0) {
		if root := p.modulePath(dir); root != "" && root != dir {
			if target := probe(root); target != "" {
				return target, nil
			}
		}
	}
	if !local {
		return "", fmt.Errorf("local import %q escapes its workspace or module root", imp.Name)
	}
	if imp.IsSystem {
		return "", nil // allow the compiler's native system lookup
	}
	target := filepath.Join(dir, name)
	if !imp.IsFile {
		target += string(filepath.Separator)
	}
	return target, nil
}

// MissingRemoteModuleError identifies an import whose metadata is absent from
// its workspace or configured module stage after exhausting the search path.
type MissingRemoteModuleError struct {
	Import       string
	MetadataPath string
}

func (e *MissingRemoteModuleError) Error() string {
	return fmt.Sprintf("remote import of `%s` failed: no metadata file at `%s`", e.Import, e.MetadataPath)
}

func (p *WorkspaceImports) resolver(fsys engine.Fs) func(string, *interfaces.Metadata, *interfaces.ImportData) (string, error) {
	if p == nil {
		return nil
	}
	return func(base string, metadata *interfaces.Metadata, imp *interfaces.ImportData) (string, error) {
		if imp.IsLocal {
			return p.resolveLocal(base, metadata, imp, func(name string) bool {
				_, err := fsys.Stat(name)
				return err == nil
			})
		}
		allAbsent := true
		name, missing, err := p.resolveRemote(base, metadata, imp, func(name string) bool {
			_, err := fsys.Stat(name)
			allAbsent = allAbsent && errors.Is(err, fs.ErrNotExist)
			return err == nil
		})
		if err == nil && missing != "" && allAbsent {
			return "", &MissingRemoteModuleError{Import: imp.Name, MetadataPath: missing}
		}
		return name, err
	}
}
