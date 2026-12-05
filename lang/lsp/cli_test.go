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
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateCLIDoesNotExecute(t *testing.T) {
	root := t.TempDir()
	entry := filepath.Join(root, "main.mcl")
	target := filepath.Join(root, "must-not-exist")
	text := fmt.Sprintf(`file %q { state => "exists", content => "payload", }
panic("validation must not execute this statement")
`, target)
	if err := os.WriteFile(entry, []byte(text), 0644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if found, err := ValidateCLI(t.Context(), entry, "", nil, true, &out); found || err != nil || out.String() != "[]\n" {
		t.Fatalf("valid program: diagnostics %v, error %v, output %q", found, err, &out)
	}
	if _, err := os.Stat(target); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("validation must not apply resources; stat %s: %v", target, err)
	}
}

func TestValidateCLIExplicitFileOutsideWorkspace(t *testing.T) {
	entry := filepath.Join(t.TempDir(), "explicit.mcl")
	if err := os.WriteFile(entry, []byte("$value = $missing\n"), 0644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if found, err := ValidateCLI(t.Context(), entry, t.TempDir(), nil, false, &out); !found || err != nil || !strings.Contains(out.String(), "$missing") {
		t.Fatalf("explicit file outside the root: diagnostics %v, error %v, output %q", found, err, &out)
	}
}
