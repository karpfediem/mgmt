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
	// CheckoutMetadata maps a staged metadata path to its checked physical
	// path. Discovery fills it before compiling an immutable snapshot.
	CheckoutMetadata map[string]string
	// CheckoutWorkspaces scopes stage aliases to their requesting workspace
	// when selected locally. Downloaded aliases have no workspace binding.
	CheckoutWorkspaces map[string]string
	// CheckoutRoots permits only the explicitly selected subtree or the
	// validated download repository, never its parent.
	CheckoutRoots map[string]WorkspaceCheckoutRoot
	// EntryWorkspace carries the requesting program's scope when a cached
	// dependency outside the workspace imports another managed module.
	EntryWorkspace string
}

// WorkspaceCheckoutRoot describes one verified physical checkout boundary.
type WorkspaceCheckoutRoot struct {
	Workspace string // set for workspace-bound local selections
	Module    string // module subdirectory within a downloaded repository
}

// ForEntry sets the workspace from a compiler entry, not from disk paths
// reached later through its dependency graph.
func (p WorkspaceImports) ForEntry(entry string) WorkspaceImports {
	p.EntryWorkspace = p.checkoutWorkspace(filepath.Dir(entry))
	return p
}

// Boundary returns the most specific applicable local import boundary.
func (p WorkspaceImports) Boundary(base string) string {
	base = filepath.Clean(base)
	if root := p.diskBoundary(base); root != "" {
		return root
	}
	return p.overlayBoundary(base)
}

func (p WorkspaceImports) checkoutBoundary(base string) string {
	if len(p.CheckoutRoots) != 0 {
		for dir := base; ; dir = filepath.Dir(dir) {
			if _, ok := p.CheckoutRoots[dir]; ok {
				return dir
			}
			if filepath.Dir(dir) == dir {
				break
			}
		}
	}
	return ""
}

func (p WorkspaceImports) diskBoundary(base string) string {
	best := p.checkoutBoundary(base)
	if len(p.ModulePath) > len(best) && containsDirectory(p.ModulePath, base) {
		best = p.ModulePath
	}
	for _, root := range p.WorkspaceRoots {
		if len(root) > len(best) && containsDirectory(root, base) {
			best = root
		}
	}
	return best
}

func (p WorkspaceImports) checkoutWorkspace(base string) string {
	var best string
	base = filepath.Clean(base)
	for _, root := range p.WorkspaceRoots {
		if len(root) > len(best) && containsDirectory(root, base) {
			best = root
		}
	}
	if best != "" {
		return best
	}
	return p.CheckoutRoots[p.checkoutBoundary(base)].Workspace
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
	// A downloaded sibling may be a leaf input. But once its raw lookup
	// has crossed above the stage symlink, stock mgmt's cleaned base no
	// longer denotes that physical directory for a relative import.
	if module := p.CheckoutRoots[root].Module; module != "" && !containsDirectory(module, base) {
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
	if root := p.checkoutWorkspace(base); root != "" {
		return filepath.Join(root, interfaces.ModuleDirectory)
	}
	return ""
}

// Resolve selects the source input for a workspace import. System modules
// have no workspace input. exists must also report blocked files as present.
// discoverCheckout, if supplied, checks the exact stage candidate on disk.
func (p WorkspaceImports) Resolve(base string, metadata *interfaces.Metadata, imp *interfaces.ImportData, exists func(string) bool, discoverCheckout func(string, string) string) (string, error) {
	if imp.IsSystem {
		return "", nil
	}
	if imp.IsLocal {
		target, err := p.localPath(base, metadata, imp)
		if err != nil || imp.IsFile {
			return target, err
		}
		for _, child := range []string{interfaces.MetadataFilename, interfaces.MainFilename} {
			if candidate := target + child; exists(candidate) {
				return candidate, nil
			}
		}
		return "", nil
	}
	name, _, err := p.resolveRemote(base, metadata, imp, exists, discoverCheckout)
	return name, err
}

// resolveRemote mirrors the compiler's metadata search and fallback. Report
// the missing stage candidate separately for the download diagnostic.
func (p WorkspaceImports) resolveRemote(base string, metadata *interfaces.Metadata, imp *interfaces.ImportData, exists func(string) bool, discoverCheckout func(string, string) string) (filename, missingStage string, err error) {
	stage := p.modulePath(base)
	if stage != "" && !strings.HasSuffix(stage, string(filepath.Separator)) {
		stage += string(filepath.Separator)
	}
	if !filepath.IsLocal(imp.Path) {
		return "", "", fmt.Errorf("module import %q escapes its module root", imp.Name)
	}
	fallback, err := interfaces.FindModulesPath(metadata, base, stage)
	if err != nil {
		return "", "", err
	}
	paths, err := interfaces.FindModulesPathList(metadata, base, stage)
	if err != nil {
		return "", "", err
	}
	name := filepath.Join(imp.Path, interfaces.MetadataFilename)
	candidate := func(dir string) string {
		// Metadata in an overlay-only directory must not implicitly
		// authorize a descendant disk workspace.
		if dir == "" || !p.AllowsRelative(dir, name) {
			return ""
		}
		path := filepath.Join(dir, name)
		if stage != "" && filepath.Clean(dir) == filepath.Clean(stage) {
			workspaceBase := base
			if metadata != nil && metadata.Main != "" {
				workspaceBase = filepath.Dir(filepath.Join(base, metadata.Main))
			}
			workspace := p.checkoutWorkspace(workspaceBase)
			if workspace == "" && p.checkoutBoundary(filepath.Clean(workspaceBase)) != "" {
				workspace = p.EntryWorkspace
			}
			physical := p.CheckoutMetadata[path]
			if physical != "" {
				if scope := p.CheckoutWorkspaces[path]; scope == "" || scope == workspace {
					return physical
				}
			} else if discoverCheckout != nil {
				if physical := discoverCheckout(path, workspace); physical != "" {
					return physical
				}
			}
		}
		return path
	}
	var checkedFallback bool
	for _, dir := range paths {
		target := candidate(dir)
		if target == "" {
			continue
		}
		if exists(target) {
			return target, "", nil
		}
		checkedFallback = checkedFallback || dir == fallback
		if dir == stage {
			missingStage = target
		}
	}
	filename = candidate(fallback)
	if filename == "" {
		return "", "", fmt.Errorf("module import %q escapes its workspace or module root", imp.Name)
	}
	// A bare source can terminate the search list before the original
	// fallback is checked. An existing fallback is not a missing module.
	if !checkedFallback && exists(filename) {
		return filename, "", nil
	}
	return filename, missingStage, nil
}

func (p WorkspaceImports) localPath(base string, metadata *interfaces.Metadata, imp *interfaces.ImportData) (string, error) {
	dir := filepath.Dir(filepath.Join(base, metadata.Main))
	if !p.AllowsRelative(dir, imp.Path) {
		return "", fmt.Errorf("local import %q escapes its workspace or module root", imp.Name)
	}
	target := filepath.Join(dir, imp.Path)
	if !imp.IsFile && !strings.HasSuffix(target, string(filepath.Separator)) {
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
			return p.localPath(base, metadata, imp)
		}
		allAbsent := true
		name, missing, err := p.resolveRemote(base, metadata, imp, func(name string) bool {
			_, err := fsys.Stat(name)
			allAbsent = allAbsent && errors.Is(err, fs.ErrNotExist)
			return err == nil
		}, nil)
		if err == nil && missing != "" && allAbsent {
			return "", &MissingRemoteModuleError{Import: imp.Name, MetadataPath: missing}
		}
		return name, err
	}
}
