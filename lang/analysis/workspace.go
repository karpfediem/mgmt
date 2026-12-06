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
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/purpleidea/mgmt/lang/interfaces"
	"github.com/purpleidea/mgmt/util"

	"golang.org/x/sys/unix"
)

// AnalyzeWorkspace analyzes entry and its imports with the compiler's regular
// import resolver. Root, entry, and the overlay keys are absolute host paths;
// entry and all overlays must be .mcl paths inside root. Overlays replace the
// file at the same cleaned path even when it does not exist on disk.
//
// Only compiler-requested .mcl and metadata.yaml files are read, without
// directory enumeration, downloads, or an ambient module directory. Saved
// inputs must be regular files; paths with symlink components below root are
// not supported. As with os.Root, the chosen root and filesystem mounts within
// it are trusted. Each file's first read is retained for this analysis, but the
// reads of different files are not an atomic filesystem snapshot.
//
// As with Analyze, a type error returns the scoped result alongside the error;
// parse and scope errors return no result. If timings is non-nil, it is reset
// and records the phases reached, including on failure.
func AnalyzeWorkspace(ctx context.Context, root, entry string, overlays map[string]string, timings *Timings) (*Result, error) {
	started := timings.start()
	if timings != nil {
		*timings = Timings{}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	workspace, entry, err := openWorkspace(root, entry, overlays)
	if err != nil {
		if timings != nil {
			timings.Input = time.Since(started)
		}
		return nil, err
	}
	defer workspace.root.Close()
	return workspace.analyze(ctx, entry, timings, started, withTypes)
}

// WorkspaceSnapshot is an immutable view of local compiler inputs. A compiler
// invocation can only read inputs in this view and indexes only what it opens.
type WorkspaceSnapshot struct {
	root    string
	files   map[string]string
	blocked map[string]bool
	dirs    map[string]struct{}
	imports *WorkspaceImports
}

// NewWorkspaceSnapshot uses already captured .mcl and metadata.yaml inputs;
// it never reads the host filesystem. Root and file keys must be clean,
// absolute paths. Blocked inputs exist but cannot be opened, so a resolver
// does not mistake them for missing files. The maps must remain immutable.
func NewWorkspaceSnapshot(root string, files map[string]string, blocked map[string]bool) *WorkspaceSnapshot {
	return newWorkspaceSnapshot(root, files, blocked, nil)
}

// NewWorkspaceSnapshotWithImports compiles an already confined view of the
// workspace and its authorized module roots. No host files are opened: the
// caller supplies all captured inputs, including blocked paths.
func NewWorkspaceSnapshotWithImports(root string, files map[string]string, blocked map[string]bool, imports WorkspaceImports) *WorkspaceSnapshot {
	return newWorkspaceSnapshot(root, files, blocked, &imports)
}

func newWorkspaceSnapshot(root string, files map[string]string, blocked map[string]bool, imports *WorkspaceImports) *WorkspaceSnapshot {
	snapshot := &WorkspaceSnapshot{root: root, files: files, blocked: blocked, dirs: make(map[string]struct{}), imports: imports}
	for path := range files {
		addWorkspaceDirs(snapshot.dirs, root, path)
	}
	for path := range blocked {
		addWorkspaceDirs(snapshot.dirs, root, path)
	}
	return snapshot
}

// Analyze runs the regular compiler on one entry and its imports in this
// snapshot. As with AnalyzeWorkspace, type errors can leave usable bindings.
func (s *WorkspaceSnapshot) Analyze(ctx context.Context, entry string, timings *Timings) (*Result, error) {
	return s.analyze(ctx, entry, timings, withTypes)
}

// Bindings runs the static compiler through scoping, without type inference.
// It returns no result if the entry or its imports could not be scoped.
func (s *WorkspaceSnapshot) Bindings(ctx context.Context, entry string) (*Result, error) {
	return s.analyze(ctx, entry, nil, bindingsOnly)
}

func (s *WorkspaceSnapshot) analyze(ctx context.Context, entry string, timings *Timings, mode analysisMode) (*Result, error) {
	started := timings.start()
	if timings != nil {
		*timings = Timings{}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	workspace, err := s.workspace(entry)
	if err != nil {
		return nil, err
	}
	return workspace.analyze(ctx, entry, timings, started, mode)
}

func (s *WorkspaceSnapshot) workspace(entry string) (*workspaceFS, error) {
	if _, ok := s.files[entry]; !ok || !workspaceInput(entry) {
		return nil, fmt.Errorf("entry %q is not in the workspace snapshot", entry)
	}
	imports := s.imports
	if imports != nil && len(imports.CheckoutRoots) != 0 {
		scoped := imports.ForEntry(entry)
		imports = &scoped
	}
	return &workspaceFS{
		rootPath: s.root,
		overlays: s.files,
		blocked:  s.blocked,
		dirs:     s.dirs,
		imports:  imports,
		sources:  make(map[string]*source),
	}, nil
}

func (w *workspaceFS) modulesPath() string {
	return filepath.Join(w.rootPath, interfaces.ModuleDirectory) + string(filepath.Separator)
}

func (w *workspaceFS) analyze(ctx context.Context, entry string, timings *Timings, started time.Time, mode analysisMode) (*Result, error) {
	return analyze(ctx, entry, util.NewIOFs(w), w.sources, w.modulesPath(), w.imports, timings, started, mode)
}

// workspaceFS adapts compiler paths (through util.NewIOFs) to one open root.
// The path supplied by NewIOFs is relative to the logical filesystem root, not
// the workspace root. Only resolve it against disk after checking its prefix.
type workspaceFS struct {
	root     *os.Root // nil for a wholly in-memory workspace snapshot
	rootPath string
	overlays map[string]string
	blocked  map[string]bool
	dirs     map[string]struct{} // directories implied by captured source paths
	imports  *WorkspaceImports
	sources  map[string]*source  // only paths opened in this analysis
}

func openWorkspace(root, entry string, overlays map[string]string) (*workspaceFS, string, error) {
	if !filepath.IsAbs(root) {
		return nil, "", fmt.Errorf("workspace root %q must be an absolute path", root)
	}
	root = filepath.Clean(root)
	entry = filepath.Clean(entry)
	if rel, ok := workspaceRelative(root, entry); !ok || rel == "." || filepath.Ext(entry) != interfaces.DotFileNameExtension {
		return nil, "", fmt.Errorf("entry %q must be an absolute .mcl path inside workspace %q", entry, root)
	}

	workspace := &workspaceFS{rootPath: root, sources: make(map[string]*source)}
	if len(overlays) > 0 {
		workspace.overlays = make(map[string]string, len(overlays))
		workspace.dirs = make(map[string]struct{})
	}
	for path, text := range overlays {
		path = filepath.Clean(path)
		if rel, ok := workspaceRelative(root, path); !ok || rel == "." || filepath.Ext(path) != interfaces.DotFileNameExtension {
			return nil, "", fmt.Errorf("overlay %q must be an absolute .mcl path inside workspace %q", path, root)
		}
		if _, ok := workspace.overlays[path]; ok {
			return nil, "", fmt.Errorf("duplicate overlay path %q", path)
		}
		workspace.overlays[path] = text
		addWorkspaceDirs(workspace.dirs, root, path)
	}

	r, err := os.OpenRoot(root)
	if err != nil {
		return nil, "", err
	}
	workspace.root = r
	return workspace, entry, nil
}

func addWorkspaceDirs(dirs map[string]struct{}, root, path string) {
	for dir := filepath.Dir(path); dir != root; dir = filepath.Dir(dir) {
		if _, exists := dirs[dir]; exists || dir == filepath.Dir(dir) {
			break
		}
		dirs[dir] = struct{}{}
	}
}

func workspaceRelative(root, path string) (string, bool) {
	if !filepath.IsAbs(path) || strings.ContainsRune(path, 0) {
		return "", false
	}
	rel, err := filepath.Rel(root, path)
	return rel, err == nil && filepath.IsLocal(rel)
}

func (w *workspaceFS) resolve(name string) (path, rel string, err error) {
	if !fs.ValidPath(name) {
		return "", "", &fs.PathError{Op: "resolve", Path: name, Err: fs.ErrInvalid}
	}
	path = filepath.Join(string(filepath.Separator), name)
	if w.imports != nil {
		// In this view the immutable file and directory maps are the full
		// authority. A missing input can never fall through to the host.
		if path == w.rootPath {
			return path, ".", nil
		}
		return path, name, nil
	}
	rel, ok := workspaceRelative(w.rootPath, path)
	if !ok {
		return "", "", &fs.PathError{Op: "resolve", Path: path, Err: fs.ErrPermission}
	}
	return path, rel, nil
}

func workspaceInput(path string) bool {
	return filepath.Ext(path) == interfaces.DotFileNameExtension || filepath.Base(path) == interfaces.MetadataFilename
}

func (w *workspaceFS) Open(name string) (fs.File, error) {
	path, text, err := w.read(name)
	if err != nil {
		return nil, err
	}
	return &workspaceFile{Reader: strings.NewReader(text), info: workspaceInfo{name: filepath.Base(path), size: int64(len(text)), mode: 0444}}, nil
}

func (w *workspaceFS) ReadFile(name string) ([]byte, error) {
	_, text, err := w.read(name)
	if err != nil {
		return nil, err
	}
	return []byte(text), nil
}

func (w *workspaceFS) Stat(name string) (fs.FileInfo, error) {
	path, rel, err := w.resolve(name)
	if err != nil {
		return nil, err
	}
	if file, ok := w.sources[path]; ok {
		return workspaceInfo{name: filepath.Base(path), size: int64(len(file.text)), mode: 0444}, nil
	}
	if w.blocked[path] {
		return workspaceInfo{name: filepath.Base(path), mode: 0444}, nil
	}
	if text, ok := w.overlays[path]; ok {
		return workspaceInfo{name: filepath.Base(path), size: int64(len(text)), mode: 0444}, nil
	}
	if rel == "." && w.root == nil {
		return workspaceInfo{name: filepath.Base(path), mode: fs.ModeDir | 0555}, nil
	}
	if _, ok := w.dirs[path]; ok {
		return workspaceInfo{name: filepath.Base(path), mode: fs.ModeDir | 0555}, nil
	}
	info, err := w.lstat(rel)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() && !workspaceInput(path) {
		return nil, &fs.PathError{Op: "stat", Path: path, Err: fs.ErrPermission}
	}
	// Let the compiler see that metadata exists even if it is not regular;
	// Open will reject it instead of silently falling through to main.mcl.
	return info, nil
}

func (w *workspaceFS) lstat(rel string) (fs.FileInfo, error) {
	if w.root == nil {
		return nil, &fs.PathError{Op: "stat", Path: rel, Err: fs.ErrNotExist}
	}
	// Do not accept a saved alias as another path to an overlaid file.
	// os.Root still enforces containment if any component changes after stat.
	for dir := filepath.Dir(rel); dir != "."; dir = filepath.Dir(dir) {
		info, err := w.root.Lstat(dir)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			return nil, &fs.PathError{Op: "stat", Path: dir, Err: fs.ErrInvalid}
		}
	}
	return w.root.Lstat(rel)
}

func (w *workspaceFS) read(name string) (path, text string, err error) {
	path, rel, err := w.resolve(name)
	if err != nil {
		return "", "", err
	}
	if !workspaceInput(path) {
		return "", "", &fs.PathError{Op: "read", Path: path, Err: fs.ErrPermission}
	}
	if file, ok := w.sources[path]; ok {
		return path, file.text, nil
	}
	if w.blocked[path] {
		return "", "", &fs.PathError{Op: "read", Path: path, Err: fs.ErrPermission}
	}
	text, ok := w.overlays[path]
	if !ok {
		text, err = w.readSaved(path, rel)
		if err != nil {
			return "", "", err
		}
	}
	w.sources[path] = &source{text: text}
	return path, text, nil
}

func (w *workspaceFS) readSaved(path, rel string) (string, error) {
	info, err := w.lstat(rel)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", &fs.PathError{Op: "read", Path: path, Err: fmt.Errorf("not a regular workspace file")}
	}
	// Even a file that changes into a FIFO after Lstat must not block Open.
	f, err := w.root.OpenFile(rel, os.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		return "", err
	}
	defer f.Close()
	actual, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !actual.Mode().IsRegular() || !os.SameFile(info, actual) {
		return "", &fs.PathError{Op: "read", Path: path, Err: fmt.Errorf("workspace file changed while opening")}
	}
	b, err := io.ReadAll(f)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

type workspaceFile struct {
	*strings.Reader
	info workspaceInfo
}

func (f *workspaceFile) Stat() (fs.FileInfo, error) { return f.info, nil }
func (f *workspaceFile) Close() error               { return nil }

type workspaceInfo struct {
	name string
	size int64
	mode fs.FileMode
}

func (i workspaceInfo) Name() string       { return i.name }
func (i workspaceInfo) Size() int64        { return i.size }
func (i workspaceInfo) Mode() fs.FileMode  { return i.mode }
func (i workspaceInfo) ModTime() time.Time { return time.Time{} }
func (i workspaceInfo) IsDir() bool        { return i.mode.IsDir() }
func (i workspaceInfo) Sys() any           { return nil }
