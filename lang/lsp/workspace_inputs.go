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
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/purpleidea/mgmt/lang/analysis"
	"github.com/purpleidea/mgmt/lang/interfaces"
	"golang.org/x/sys/unix"
)

const (
	workspaceMaxScanEntries = 32_768
	workspaceMaxProbes      = 65_536
	workspaceMaxSourceSize  = 2 << 20
	workspaceMaxSourceBytes = 64 << 20
)

// workspaceIndex keeps only the last workspace's inputs. A request takes a
// fresh view of directory entries and file identities before reusing saved
// contents; open buffers reuse syntax only while their text is unchanged.
type workspaceIndex struct {
	root  string
	saved map[string]workspaceSavedInput
	open  map[string]*workspaceSyntax
}

type workspaceSavedInput struct {
	info fs.FileInfo
	file *workspaceSyntax
}

type workspacePathInfo struct {
	info fs.FileInfo
	err  error
}

type workspaceInputs struct {
	ctx              context.Context
	rootPath         string
	root             *os.Root
	imports          analysis.WorkspaceImports
	disks            map[string]workspaceDisk
	overlay          map[string]string
	ambiguous        map[string]bool
	previous         map[string]workspaceSavedInput
	saved            map[string]workspaceSavedInput
	previousOpen     map[string]*workspaceSyntax
	open             map[string]*workspaceSyntax
	stats            map[string]workspacePathInfo
	parsed           map[string]*workspaceSyntax
	sources          map[string]string
	blocked          map[string]bool
	oversized        map[string]bool
	remaining        int // source bytes, including overlays and cache hits
	incomplete       bool
	renameIncomplete bool
}

type workspaceDisk struct {
	root *os.Root
	err  error
}

func workspacePathWithin(root, name string) bool {
	root = filepath.Clean(root)
	return filepath.IsAbs(root) && filepath.IsAbs(name) && name != root &&
		filepath.Clean(name) == name && !strings.ContainsRune(name, 0) &&
		strings.HasPrefix(name, workspaceRootPrefix(root))
}

func workspaceRootPrefix(root string) string {
	if strings.HasSuffix(root, string(filepath.Separator)) {
		return root
	}
	return root + string(filepath.Separator)
}

func workspaceSourceName(name string) bool {
	return filepath.Ext(name) == interfaces.DotFileNameExtension || filepath.Base(name) == interfaces.MetadataFilename
}

func openDiscoveryRoot(roots []string, target string) *os.Root {
	var matching []string
	for _, root := range roots {
		root = filepath.Clean(root)
		// A volume root is not a useful navigation boundary: it can contain
		// devices and arbitrarily large system and administrative trees.
		if filepath.Dir(root) == root || !workspacePathWithin(root, target) {
			continue
		}
		matching = append(matching, root)
	}
	slices.SortFunc(matching, func(a, b string) int { return len(b) - len(a) })
	for _, name := range matching {
		if root, err := openGuardedRoot(name); err == nil {
			return root
		}
	}
	return nil
}

func openGuardedRoot(name string) (*os.Root, error) {
	volume := filepath.VolumeName(name) + string(filepath.Separator)
	relative := strings.TrimPrefix(name, volume)
	if !filepath.IsAbs(name) || relative == "" || filepath.Clean(name) != name {
		return nil, fs.ErrPermission
	}
	// Use the volume only to pin successive directory components. Never
	// expose its handle to an inventory or use it to open compiler inputs.
	root, err := os.OpenRoot(volume)
	if err != nil {
		return nil, err
	}
	for component := range strings.SplitSeq(relative, string(filepath.Separator)) {
		info, err := root.Lstat(component)
		if err != nil || !info.IsDir() {
			root.Close()
			if err != nil {
				return nil, err
			}
			return nil, fs.ErrPermission
		}
		child, err := root.OpenRoot(component)
		root.Close()
		if err != nil {
			return nil, err
		}
		if actual, err := child.Stat("."); err != nil || !os.SameFile(info, actual) {
			child.Close()
			return nil, fs.ErrPermission
		}
		root = child
	}
	return root, nil
}

// inputs takes a fresh bounded view of the inputs encountered by one graph.
// Without a disk handle, the view can only contain open editor buffers.
func (i *workspaceIndex) inputs(ctx context.Context, rootPath string, root *os.Root, overlay map[string]string, ambiguous map[string]bool) *workspaceInputs {
	if root != nil {
		rootPath = root.Name()
	}
	rootPath = filepath.Clean(rootPath)
	if i.root != rootPath {
		i.saved, i.open = nil, nil
		i.root = rootPath
	}
	w := &workspaceInputs{
		ctx:          ctx,
		rootPath:     rootPath,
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
	if root != nil {
		w.imports.WorkspaceRoots = []string{rootPath}
	} else {
		w.imports.OverlayRoots = []string{rootPath}
	}
	return w
}

func (w *workspaceInputs) close() {
	for _, disk := range w.disks {
		if disk.root != nil {
			disk.root.Close()
		}
	}
	if w.root != nil {
		w.root.Close()
	}
}

func (w *workspaceInputs) disk(root string) (*os.Root, error) {
	if root == w.rootPath && w.root != nil {
		return w.root, nil
	}
	if disk, ok := w.disks[root]; ok {
		return disk.root, disk.err
	}
	_, checkout := w.imports.CheckoutRoots[root]
	if root == "" || root != w.imports.ModulePath && !slices.Contains(w.imports.WorkspaceRoots, root) && !checkout {
		return nil, fs.ErrNotExist // overlay-only boundary
	}
	fd, err := openGuardedRoot(root)
	if w.disks == nil {
		w.disks = make(map[string]workspaceDisk)
	}
	w.disks[root] = workspaceDisk{fd, err}
	return fd, err
}

func (w *workspaceInputs) boundary(name string) string {
	return w.imports.Boundary(filepath.Dir(name))
}

func workspaceRelativeName(root, name string) string {
	return strings.TrimPrefix(name, workspaceRootPrefix(root))
}

func (w *workspaceInputs) stat(name string) (fs.FileInfo, error) {
	if p, ok := w.stats[name]; ok {
		return p.info, p.err
	}
	if err := w.ctx.Err(); err != nil {
		return nil, err
	}
	root := w.boundary(name)
	if !workspacePathWithin(root, name) {
		return nil, fs.ErrPermission
	}
	disk, err := w.disk(root)
	if err != nil {
		return nil, err
	}
	if len(w.stats) >= workspaceMaxProbes {
		w.incomplete = true
		return nil, fs.ErrPermission
	}

	var p workspacePathInfo
	if parent := filepath.Dir(name); parent != root {
		info, err := w.stat(parent)
		if err == nil && !info.IsDir() {
			err = fs.ErrPermission
		}
		p.err = err
	}
	if p.err == nil {
		p.info, p.err = disk.Lstat(workspaceRelativeName(root, name))
	}
	w.stats[name] = p
	return p.info, p.err
}

func (w *workspaceInputs) read(name string) *workspaceSyntax {
	if !workspaceSourceName(name) || !workspacePathWithin(w.boundary(name), name) {
		return nil
	}
	if file, ok := w.parsed[name]; ok {
		return file
	}
	if w.ctx.Err() != nil {
		return nil
	}
	if len(w.parsed) >= workspaceMaxProbes {
		w.incomplete = true
		return nil
	}

	file := w.readInput(name)
	w.parsed[name] = file
	if file != nil {
		w.remaining -= len(file.text)
		w.sources[name] = file.text
		if m := file.metadata; m != nil {
			dir := filepath.Dir(name)
			if !w.imports.AllowsRelative(dir, m.Main) || !w.imports.AllowsRelative(dir, m.Path) || !w.imports.AllowsRelative(dir, m.Files) {
				// Keep the text for error reporting, not as compiler input.
				w.blocked[name] = true
				w.renameIncomplete = true
				w.parsed[name] = nil
				return nil
			}
		}
	}
	return file
}

func (w *workspaceInputs) readInput(name string) *workspaceSyntax {
	info, err := w.stat(name)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		w.renameIncomplete = true
		w.blocked[name] = true
		return nil
	}
	text, open := w.overlay[name]
	if w.ambiguous[name] || info != nil && !info.Mode().IsRegular() {
		// An existing but invalid metadata file must not cause a directory
		// import to fall back to main.mcl (or to a lower-priority module).
		w.blocked[name] = true
		return nil
	}
	if open {
		if len(text) > workspaceMaxSourceSize {
			w.oversized[name] = true
			w.blocked[name] = true
			return nil
		}
		if len(text) > w.remaining {
			w.incomplete = true
			w.blocked[name] = true
			return nil
		}
		file := w.previousOpen[name]
		if file == nil || file.text != text {
			file = parseWorkspaceSyntax(name, text)
		}
		w.open[name] = file
		return file
	}
	if info == nil {
		return nil
	}
	if info.Size() > workspaceMaxSourceSize {
		w.oversized[name] = true
		w.blocked[name] = true
		return nil
	}
	if info.Size() > int64(w.remaining) {
		w.incomplete = true
		w.blocked[name] = true
		return nil
	}
	limit := min(workspaceMaxSourceSize, w.remaining)

	previous := w.previous[name]
	if previous.file != nil && unchangedWorkspaceFile(previous.info, info) {
		w.saved[name] = previous
		return previous.file
	}
	// O_NONBLOCK prevents waiting on a FIFO substituted since Lstat;
	// O_NOFOLLOW rejects a substituted leaf symlink. os.Root confines
	// resolution even if an ancestor changes while opening the file.
	root := w.boundary(name)
	disk, _ := w.disk(root) // regular info above came from this disk handle
	f, err := disk.OpenFile(workspaceRelativeName(root, name), os.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW, 0)
	if err != nil {
		w.blocked[name] = true
		return nil
	}
	defer f.Close()
	actual, err := f.Stat()
	if err != nil || !actual.Mode().IsRegular() || !os.SameFile(info, actual) {
		w.blocked[name] = true
		return nil
	}
	b, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err != nil || len(b) > limit {
		w.incomplete = w.incomplete || len(b) > w.remaining
		if len(b) > workspaceMaxSourceSize {
			w.oversized[name] = true
		}
		w.blocked[name] = true
		return nil
	}
	text = string(b)
	file := previous.file
	if file == nil || file.text != text {
		file = parseWorkspaceSyntax(name, text)
	}
	w.saved[name] = workspaceSavedInput{info: actual, file: file}
	return file
}

func unchangedWorkspaceFile(a, b fs.FileInfo) bool {
	if !os.SameFile(a, b) || a.Size() != b.Size() || !a.ModTime().Equal(b.ModTime()) {
		return false
	}
	return sameWorkspaceChangeTime(a, b)
}

// walk inventories candidate entry names, never following symlinks. Imports
// may explicitly name a source in a directory that isn't inventoried here.
func (w *workspaceInputs) walk(limit int) []string {
	return w.walkFrom(w.rootPath, &limit)
}

func (w *workspaceInputs) walkFrom(root string, remaining *int) []string {
	disk, err := w.disk(root)
	if err != nil {
		w.renameIncomplete = w.renameIncomplete || !errors.Is(err, fs.ErrNotExist)
		return nil
	}
	type directory struct {
		name string
		info fs.FileInfo
	}
	queue := []directory{{name: root}}
	modules := filepath.Join(root, interfaces.ModuleDirectory)
	var entries []string
	for len(queue) > 0 && *remaining > 0 && !w.incomplete && w.ctx.Err() == nil {
		dir := queue[0]
		queue = queue[1:]
		w.walkDirectory(disk, root, dir.name, dir.info, remaining, func(name string, entry fs.DirEntry) {
			if entry.Type()&fs.ModeSymlink != 0 {
				return
			}
			if entry.IsDir() {
				if strings.HasPrefix(entry.Name(), ".") || entry.Name() == "node_modules" || entry.Name() == "vendor" ||
					name == modules || name == w.imports.ModulePath || slices.Contains(w.imports.WorkspaceRoots, name) {
					return
				}
				info, err := w.stat(name)
				if err == nil && info.IsDir() {
					queue = append(queue, directory{name: name, info: info})
				} else {
					w.renameIncomplete = true
				}
			} else if entry.Type().IsRegular() && workspaceSourceName(name) {
				entries = append(entries, name)
			}
		})
	}
	if *remaining == 0 {
		w.incomplete = true
	}
	return entries
}

func (w *workspaceInputs) walkDirectory(disk *os.Root, root, name string, expected fs.FileInfo, remaining *int, visit func(string, fs.DirEntry)) {
	rel := "."
	if name != root {
		rel = workspaceRelativeName(root, name)
	}
	f, err := disk.OpenFile(rel, os.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		w.renameIncomplete = true
		return
	}
	defer f.Close()
	actual, err := f.Stat()
	if err != nil || expected != nil && !os.SameFile(expected, actual) {
		w.renameIncomplete = true
		return
	}
	for *remaining > 0 && w.ctx.Err() == nil {
		batch, err := f.ReadDir(min(256, *remaining))
		*remaining -= len(batch)
		for _, entry := range batch {
			visit(filepath.Join(name, entry.Name()), entry)
		}
		if err != nil && !errors.Is(err, io.EOF) {
			w.renameIncomplete = true
		}
		if err != nil || len(batch) == 0 {
			return
		}
	}
}
