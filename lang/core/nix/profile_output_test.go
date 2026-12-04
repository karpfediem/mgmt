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
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/purpleidea/mgmt/lang/interfaces"
	"github.com/purpleidea/mgmt/lang/types"
)

func TestProfileOutput(t *testing.T) {
	root := t.TempDir()
	store := filepath.Join(root, "store")
	t.Setenv("NIX_STORE_DIR", store)
	if err := os.Mkdir(store, 0700); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(store, strings.Repeat("a", 32)+"-one")
	aliasOutput := filepath.Join(store, strings.Repeat("b", 32)+"-two")
	if err := os.Mkdir(output, 0700); err != nil {
		t.Fatal(err)
	}
	symlink := func(target, link string) {
		t.Helper()
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	symlink(output, aliasOutput)

	// A user's profile may be an alias to Nix's profiles directory.
	profile := filepath.Join(root, "state", "profile")
	alias := filepath.Join(root, ".nix-profile")
	symlink(profile, alias)
	switchTo := func(gen string) {
		t.Helper()
		symlink(gen, profile+".new")
		if err := os.Rename(profile+".new", profile); err != nil {
			t.Fatal(err)
		}
	}

	f := &ProfileOutputFunc{}
	events := make(chan struct{}, 1)
	if err := f.Init(&interfaces.Init{Event: func(ctx context.Context) error {
		select {
		case events <- struct{}{}:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	stopped := make(chan error, 1)
	go func() { stopped <- f.Stream(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-stopped; err != nil {
			t.Errorf("stream returned %v", err)
		}
	})
	sample := func(path, expected string) {
		t.Helper()
		value, err := f.Call(ctx, []types.Value{&types.StrValue{V: path}})
		if err != nil || value.Str() != expected {
			t.Fatalf("profile %q: got %v, %v; want %q", path, value, err, expected)
		}
	}
	changed := func() {
		t.Helper()
		select {
		case <-events:
		case <-ctx.Done():
			t.Fatal("no filesystem notification")
		}
	}
	sample(alias, "") // The directory does not yet exist.
	if err := os.Mkdir(filepath.Dir(profile), 0700); err != nil {
		t.Fatal(err)
	}
	symlink(output, profile+"-1-link")
	symlink(aliasOutput, profile+"-2-link")
	switchTo("profile-1-link")
	changed()
	sample(alias, output)

	switchTo("profile-2-link")
	changed()
	sample(alias, aliasOutput) // Preserve the symlink-valued output's own identity.
	switchTo("profile-1-link")
	changed()
	sample(alias, output)

	// Changing the input selects a new path and releases old watches.
	other := filepath.Join(root, "other")
	sample(other, "")
	symlink(aliasOutput, other)
	changed()
	sample(other, aliasOutput)
	if err := os.Remove(aliasOutput); err != nil {
		t.Fatal(err)
	}
	changed()
	sample(other, "") // Dangling store output.
}

func TestStoreOutputWatch(t *testing.T) {
	store := t.TempDir()
	path := filepath.Join(store, strings.Repeat("a", 32)+"-one")
	check := func(target, expectedParent string) {
		t.Helper()
		watcher, err := fsnotify.NewWatcher()
		if err != nil {
			t.Fatal(err)
		}
		defer watcher.Close()
		w := &profileWatch{watcher: watcher, entries: make(map[string]bool)}
		got, err := w.storeOutput(path)
		if err != nil || got != target {
			t.Fatalf("got %q, %v; want %q", got, err, target)
		}
		if dirs := watcher.WatchList(); !slices.Equal(dirs, []string{expectedParent}) {
			t.Fatalf("watching %v, want only %q", dirs, expectedParent)
		}
	}
	check("", store)
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	check(path, path)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("other", path); err != nil {
		t.Fatal(err)
	}
	check(path, store)
}
