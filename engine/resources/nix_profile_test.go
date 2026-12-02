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
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/purpleidea/mgmt/engine"
)

func TestNixProfileValidate(t *testing.T) {
	const profile = "/var/lib/mgmt/profiles/work"
	const output = "/nix/store/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa-tools"
	tests := []struct {
		profile, target string
		valid           bool
	}{
		{profile, output, true},
		{"relative", output, false},
		{profile + "/../work", output, false},
		{"/", output, false},
		{profile, "github:example/tools", false},
		{profile, output + "/bin", false},
		{profile, output + ".drv", false},
	}
	for _, tc := range tests {
		res := &NixProfileRes{Target: tc.target}
		res.SetName(tc.profile)
		if err := res.Validate(); (err == nil) != tc.valid {
			t.Errorf("Validate(%q, %q) = %v, want valid=%t", tc.profile, tc.target, err, tc.valid)
		}
	}
}

// Use a private local store. Its logical /nix/store paths refer to objects
// under the test directory; the machine's own store and profiles are unused.
func TestNixProfileGenerations(t *testing.T) {
	for _, tool := range []string{"nix-store", "nix-env"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("requires %s: %v", tool, err)
		}
	}
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("NIX_REMOTE", "local?root="+filepath.Join(dir, "root"))
	t.Setenv("NIX_CONFIG", "substituters =\nexperimental-features = nix-command")
	command := func(tool string, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), tool, args...)
		cmd.Stderr = t.Output()
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%s %v: %v", tool, args, err)
		}
		return strings.TrimSpace(string(out))
	}
	source := filepath.Join(dir, "tools-a")
	if err := os.WriteFile(source, []byte("tools"), 0600); err != nil {
		t.Fatal(err)
	}
	a := command("nix-store", "--add", source)
	alias := filepath.Join(dir, "tools-b")
	if err := os.Symlink(a, alias); err != nil {
		t.Fatal(err)
	}
	// A symlink-valued output must preserve its own store path as identity.
	b := command("nix-store", "--add", alias)
	profile := filepath.Join(dir, "tools")
	res := &NixProfileRes{Target: a}
	res.SetName(profile)
	if err := res.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := res.Init(&engine.Init{Logf: t.Logf}); err != nil {
		t.Fatal(err)
	}
	check := func(apply, wantOK bool) {
		t.Helper()
		ok, err := res.CheckApply(t.Context(), apply)
		if err != nil || ok != wantOK {
			t.Fatalf("CheckApply(apply=%t, target=%s) = (%t, %v), want (%t, nil)", apply, res.Target, ok, err, wantOK)
		}
	}
	active := func(generation, wantOutput string) {
		t.Helper()
		gen, err := os.Readlink(profile)
		if err != nil || filepath.Base(gen) != generation {
			t.Fatalf("active link = (%q, %v), want %q", gen, err, generation)
		}
		target, err := os.Readlink(filepath.Join(dir, generation))
		if err != nil || target != wantOutput {
			t.Fatalf("generation target = (%q, %v), want %q", target, err, wantOutput)
		}
	}

	check(false, false)
	if _, err := os.Lstat(profile); !os.IsNotExist(err) {
		t.Fatalf("noop created a profile: %v", err)
	}
	check(true, false)
	active("tools-1-link", a)
	check(true, true)
	active("tools-1-link", a)
	res.Target = b
	check(false, false)
	active("tools-1-link", a)
	check(true, false)
	active("tools-2-link", b)
	command("nix-env", "--profile", profile, "--switch-generation", "1")
	res.Target = a
	check(true, true)
	active("tools-1-link", a)
	res.Target = "/nix/store/00000000000000000000000000000000-unavailable"
	if ok, err := res.CheckApply(t.Context(), true); ok || err == nil {
		t.Fatalf("applying unavailable output = (%t, %v), want failure", ok, err)
	}
	active("tools-1-link", a)
	if _, err := os.Lstat(filepath.Join(dir, "tools-3-link")); !os.IsNotExist(err) {
		t.Fatalf("unexpected generation after rollback or failed apply: %v", err)
	}

	for _, symlink := range []bool{false, true} {
		conflict := filepath.Join(t.TempDir(), "tools")
		if symlink {
			if err := os.Symlink(a, conflict); err != nil {
				t.Fatal(err)
			}
		} else if err := os.WriteFile(conflict, []byte("keep"), 0600); err != nil {
			t.Fatal(err)
		}
		res.SetName(conflict)
		res.Target = a
		if ok, err := res.CheckApply(t.Context(), true); ok || err == nil {
			t.Fatalf("applying over unmanaged file (symlink=%t) = (%t, %v), want failure", symlink, ok, err)
		}
		if symlink {
			if got, err := os.Readlink(conflict); got != a || err != nil {
				t.Fatalf("unmanaged symlink changed: %q, %v", got, err)
			}
		} else if got, err := os.ReadFile(conflict); string(got) != "keep" || err != nil {
			t.Fatalf("unmanaged file changed: %q, %v", got, err)
		}
	}
}

func TestNixProfileWatch(t *testing.T) {
	for _, name := range []string{"tools", "tools-1-link"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			profile := filepath.Join(dir, "tools")
			res := &NixProfileRes{Target: "/nix/store/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa-tools"}
			res.SetName(profile)
			if err := os.Symlink("tools-1-link", profile); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(res.Target, filepath.Join(dir, "tools-1-link")); err != nil {
				t.Fatal(err)
			}
			replacement := filepath.Join(t.TempDir(), "link")
			if err := os.Symlink("replacement", replacement); err != nil {
				t.Fatal(err)
			}
			events := make(chan struct{})
			if err := res.Init(&engine.Init{
				Event: func(ctx context.Context) error {
					select {
					case events <- struct{}{}:
						return nil
					case <-ctx.Done():
						return ctx.Err()
					}
				},
			}); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { done <- res.Watch(ctx) }()
			t.Cleanup(func() {
				cancel()
				select {
				case <-done:
				case <-time.After(5 * time.Second):
					t.Error("profile watcher did not stop on cancellation")
				}
			})
			expectEvent := func() {
				t.Helper()
				select {
				case <-events:
				case <-time.After(5 * time.Second):
					t.Fatal("no profile watch event")
				}
			}
			expectEvent() // Initial check after watch installation.
			if err := os.Rename(replacement, filepath.Join(dir, name)); err != nil {
				t.Fatal(err)
			}
			expectEvent()
		})
	}
}
