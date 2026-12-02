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

package resources

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/purpleidea/mgmt/engine"
	"github.com/purpleidea/mgmt/engine/traits"
	"github.com/purpleidea/mgmt/util/recwatch"
)

func init() {
	engine.RegisterResource(KindNixProfile, func() engine.Res { return &NixProfileRes{} })
}

// KindNixProfile is the resource kind.
const KindNixProfile = "nix:profile"

var nixStoreBase = regexp.MustCompile(`^[0-9abcdfghijklmnpqrsvwxyz]{32}-[A-Za-z0-9+._?=-]{1,211}$`)
var nixGenerationSuffix = regexp.MustCompile(`^[1-9][0-9]*-link$`)

// NixProfileRes selects an exact local output as the active generation of a
// named Nix profile. The resource name is the absolute profile path. Nix owns
// the generation links and registers the corresponding garbage collection
// roots.
type NixProfileRes struct {
	traits.Base

	// Target is the full store path of the output to select. A nix:closure
	// dependency can substitute or realise it before the profile switches.
	Target string `lang:"target" yaml:"target"`

	init *engine.Init
}

// Default returns the resource defaults.
func (obj *NixProfileRes) Default() engine.Res {
	return &NixProfileRes{}
}

func nixProfileStoreDir() string {
	if dir := os.Getenv("NIX_STORE_DIR"); dir != "" {
		return filepath.Clean(dir)
	}
	return "/nix/store"
}

func nixProfileOutput(path string) bool {
	return filepath.IsAbs(path) && path == filepath.Clean(path) &&
		filepath.Dir(path) == nixProfileStoreDir() && nixStoreBase.MatchString(filepath.Base(path)) &&
		!strings.HasSuffix(path, ".drv")
}

// Validate checks the profile identity and its desired store output.
func (obj *NixProfileRes) Validate() error {
	path := obj.Name()
	if !filepath.IsAbs(path) || path != filepath.Clean(path) || path == "/" {
		return fmt.Errorf("name must be a canonical absolute profile path: %q", path)
	}
	storeDir := nixProfileStoreDir()
	if path == storeDir || nixPathUnderDir(path, storeDir) {
		return fmt.Errorf("profile must be outside the Nix store: %q", path)
	}
	if !nixProfileOutput(obj.Target) {
		return fmt.Errorf("target must be an output path in the Nix store: %q", obj.Target)
	}
	return nil
}

// Init saves the engine callbacks.
func (obj *NixProfileRes) Init(init *engine.Init) error {
	obj.init = init
	return nil
}

// Cleanup releases resource state.
func (obj *NixProfileRes) Cleanup() error {
	return nil
}

// generation reports whether path is a canonical generation link for this
// profile.
func (obj *NixProfileRes) generation(path string) bool {
	suffix, ok := strings.CutPrefix(path, obj.Name()+"-")
	return ok && nixGenerationSuffix.MatchString(suffix)
}

// Watch observes directory entries because Nix switches a profile by rename.
// The same directory contains its numbered generation links.
func (obj *NixProfileRes) Watch(ctx context.Context) error {
	parent := filepath.Dir(obj.Name())
	watcher, err := recwatch.NewRecWatcher(parent+"/", false)
	if err != nil {
		return err
	}
	defer watcher.Close()

	ready := watcher.Ready()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ready:
			ready = nil // Initial check after the directory watch is installed.
		case event, ok := <-watcher.Events():
			if !ok {
				if ctx.Err() != nil {
					return nil
				}
				return fmt.Errorf("profile directory watch closed unexpectedly")
			}
			if event.Error != nil {
				return event.Error
			}
			path := event.Body.Name
			if filepath.Dir(path) == parent && path != obj.Name() && !obj.generation(path) {
				continue // unrelated entry in a shared profiles directory
			}
		}
		if err := obj.init.Event(ctx); err != nil {
			return err
		}
	}
}

// currentOutput reads exactly two links. Resolving all symlinks would lose the
// identity of an output that is itself a symlink.
func (obj *NixProfileRes) currentOutput() (string, error) {
	profile := obj.Name()
	link, err := os.Readlink(profile)
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	// Nix normally uses a relative basename, but the same absolute sibling
	// also identifies the numbered generation.
	if link == filepath.Base(link) {
		link = filepath.Join(filepath.Dir(profile), link)
	}
	if !obj.generation(link) {
		return "", fmt.Errorf("profile %q points outside its numbered generations: %q", profile, link)
	}

	output, err := os.Readlink(link)
	if os.IsNotExist(err) {
		return "", nil // generation link was removed
	}
	if err != nil {
		return "", err
	}
	if !nixProfileOutput(output) {
		return "", fmt.Errorf("generation %q points outside the Nix store outputs: %q", link, output)
	}
	return output, nil
}

func runNixProfileCommand(ctx context.Context, name string, args ...string) error {
	output, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("%s: %w: %s", name, err, nixTrimForLog(string(output)))
	}
	return nil
}

// CheckApply selects a generation only when the active one differs. An older
// generation may already be correct following a deliberate rollback.
func (obj *NixProfileRes) CheckApply(ctx context.Context, apply bool) (bool, error) {
	current, err := obj.currentOutput()
	if err != nil {
		return false, err
	}
	if current != obj.Target && !apply {
		return false, nil
	}
	// A symlink alone does not establish that Nix has registered an output.
	if err := runNixProfileCommand(ctx, "nix-store", "--check-validity", obj.Target); err != nil {
		return false, fmt.Errorf("checking local output %q: %w", obj.Target, err)
	}
	if current == obj.Target {
		return true, nil
	}
	if err := os.MkdirAll(filepath.Dir(obj.Name()), 0755); err != nil {
		return false, err
	}
	// Delegate atomic switching and GC roots to Nix. If GC races the
	// validity check, fetching/building must stay with the closure's policy.
	if err := runNixProfileCommand(ctx, "nix-env", "--option", "substitute", "false",
		"--option", "builders", "", "--option", "max-jobs", "0",
		"--profile", obj.Name(), "--set", obj.Target); err != nil {
		return false, fmt.Errorf("setting profile %q: %w", obj.Name(), err)
	}
	current, err = obj.currentOutput()
	if err != nil {
		return false, err
	}
	if current != obj.Target {
		return false, fmt.Errorf("profile %q selected %q, expected %q", obj.Name(), current, obj.Target)
	}
	return false, nil
}

// Cmp compares desired profile state.
func (obj *NixProfileRes) Cmp(r engine.Res) error {
	res, ok := r.(*NixProfileRes)
	if !ok {
		return fmt.Errorf("not a %s", obj.Kind())
	}
	if obj.Target != res.Target {
		return fmt.Errorf("the Target differs")
	}
	return nil
}
