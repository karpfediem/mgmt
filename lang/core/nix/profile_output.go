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

package corenix

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/fsnotify/fsnotify"
	"github.com/purpleidea/mgmt/lang/funcs"
	"github.com/purpleidea/mgmt/lang/interfaces"
	"github.com/purpleidea/mgmt/lang/types"
	"github.com/purpleidea/mgmt/util/nix"
)

// ModuleName is the prefix shared by the Nix functions.
const ModuleName = "nix"

// ProfileOutputFuncName is the registered function name.
const ProfileOutputFuncName = "profile_output"

func init() {
	funcs.ModuleRegister(ModuleName, ProfileOutputFuncName, func() interfaces.Func { return &ProfileOutputFunc{} })
}

var _ interfaces.StreamableFunc = &ProfileOutputFunc{}

// ProfileOutputFunc reports the store output selected by a local profile. It
// returns an empty string when the profile has no existing store output.
// A symlink-valued output is identified by its own store path.
type ProfileOutputFunc struct {
	interfaces.Textarea
	init  *interfaces.Init
	input chan *profileWatch
}

func (obj *ProfileOutputFunc) String() string { return ProfileOutputFuncName }

func (obj *ProfileOutputFunc) ArgGen(index int) (string, error) {
	if index != 0 {
		return "", fmt.Errorf("invalid profile_output argument index %d", index)
	}
	return "path", nil
}

func (obj *ProfileOutputFunc) Validate() error { return nil }

func (obj *ProfileOutputFunc) Info() *interfaces.Info {
	return &interfaces.Info{Sig: types.NewType("func(path str) str")}
}

func (obj *ProfileOutputFunc) Init(init *interfaces.Init) error {
	obj.init = init
	obj.input = make(chan *profileWatch)
	return nil
}

// Call arms the watches before reading the corresponding directory entries.
// Even a rename during the initial read therefore schedules another sample.
func (obj *ProfileOutputFunc) Call(ctx context.Context, args []types.Value) (types.Value, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("expected a profile path")
	}
	if obj.init == nil {
		return nil, funcs.ErrCantSpeculate
	}
	path := args[0].Str()
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || path == "/" {
		return nil, fmt.Errorf("expected a canonical absolute profile path: %q", path)
	}
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}
	watch := &profileWatch{watcher: watcher, entries: make(map[string]bool)}
	output, err := watch.read(path)
	if err != nil {
		watcher.Close()
		return nil, err
	}
	select {
	case obj.input <- watch:
		return &types.StrValue{V: output}, nil
	case <-ctx.Done():
		watcher.Close()
		return nil, ctx.Err()
	}
}

// Stream notifies the engine when any component used by the last sample has
// changed. An input change replaces the entire set of watched paths.
func (obj *ProfileOutputFunc) Stream(ctx context.Context) error {
	var active *profileWatch
	var events <-chan fsnotify.Event
	var failures <-chan error
	defer func() {
		if active != nil {
			active.watcher.Close()
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return nil
		case next := <-obj.input:
			if active != nil {
				active.watcher.Close()
			}
			active = next
			events, failures = active.watcher.Events, active.watcher.Errors
			continue
		case event := <-events:
			if !active.entries[event.Name] || event.Op&(fsnotify.Create|fsnotify.Remove|fsnotify.Rename|fsnotify.Chmod) == 0 {
				continue
			}
		case err := <-failures:
			if !errors.Is(err, fsnotify.ErrEventOverflow) {
				return err
			}
		}

		// One invalidation suffices until Call installs the next watch.
		events, failures = nil, nil
		if err := obj.init.Event(ctx); err != nil {
			return err
		}
	}
}

// profileWatch walks the profile and every symlink in lookup order. Watching
// directory entries catches Nix's atomic renames, including aliases into a
// different profiles directory and profiles whose parents do not yet exist.
type profileWatch struct {
	watcher *fsnotify.Watcher
	entries map[string]bool
}

func (w *profileWatch) read(path string) (string, error) {
	dir := "/"
	parts := strings.Split(path[1:], "/")
	hops := 0
	store := nix.StoreDir()
	for len(parts) > 0 {
		part := parts[0]
		parts = parts[1:]
		switch part {
		case "", ".":
			continue
		case "..":
			dir = filepath.Dir(dir)
			continue
		}
		name := filepath.Join(dir, part)
		if dir == store {
			if len(parts) != 0 || !nix.IsOutputPath(name) {
				return "", nil
			}
			return w.storeOutput(name)
		}
		if err := w.watcher.Add(dir); err != nil {
			if os.IsNotExist(err) || errors.Is(err, syscall.ENOTDIR) {
				return "", nil // An already watched parent changed.
			}
			return "", err
		}
		w.entries[name] = true
		info, err := os.Lstat(name)
		if os.IsNotExist(err) || errors.Is(err, syscall.ENOTDIR) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			hops++
			if hops > 40 {
				return "", nil // Link cycle or too many indirections.
			}
			target, err := os.Readlink(name)
			if os.IsNotExist(err) || errors.Is(err, syscall.EINVAL) || errors.Is(err, syscall.ENOTDIR) {
				return "", nil // Replaced between lstat and readlink.
			}
			if err != nil {
				return "", err
			}
			if filepath.IsAbs(target) {
				dir = "/"
			}
			parts = append(strings.Split(target, "/"), parts...)
			continue
		}
		if !info.IsDir() {
			return "", nil
		}
		dir = name
	}
	return "", nil
}

// storeOutput watches the selected object itself when possible. A watch on
// the store directory would deliver every unrelated build to every profile.
// A missing entry or symlink needs the parent watch: fsnotify follows links.
func (w *profileWatch) storeOutput(path string) (string, error) {
	w.entries[path] = true
	before, err := os.Lstat(path)
	if err == nil && before.Mode()&os.ModeSymlink == 0 {
		if err := w.watcher.Add(path); err == nil {
			after, err := os.Lstat(path)
			if err == nil && os.SameFile(before, after) {
				return path, nil
			}
		} else if !os.IsNotExist(err) {
			return "", err
		}
	}
	// The entry could have changed between lstat and add. Arm the parent
	// before inspecting it again, including when a dangling target appears.
	if err := w.watcher.Add(filepath.Dir(path)); err != nil {
		if os.IsNotExist(err) || errors.Is(err, syscall.ENOTDIR) {
			return "", nil // Its parent was already watched.
		}
		return "", err
	}
	if _, err := os.Lstat(path); err != nil {
		if os.IsNotExist(err) || errors.Is(err, syscall.ENOTDIR) {
			return "", nil
		}
		return "", err
	}
	return path, nil
}
