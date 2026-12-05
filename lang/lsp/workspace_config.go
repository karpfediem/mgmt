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
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const moduleRootsEnv = "MCL_MODULE_ROOTS"

func parseWorkspaceModuleRoots(raw json.RawMessage) []string {
	type options struct {
		ModuleRoots []string `json:"moduleRoots"`
		MCL         *options `json:"mcl"`
	}
	var opts options
	if json.Unmarshal(raw, &opts) != nil {
		return nil
	}
	for current := &opts; current != nil; current = current.MCL {
		if len(current.ModuleRoots) > 0 {
			return current.ModuleRoots
		}
	}
	return nil
}

func configuredModuleRoots(workspaceRoots, configured []string) []string {
	if len(configured) == 0 {
		configured = filepath.SplitList(os.Getenv(moduleRootsEnv))
	}
	var roots []string
	for _, root := range configured {
		root = strings.TrimSpace(root)
		if root == "" || strings.ContainsRune(root, 0) || slices.Contains(strings.Split(root, string(filepath.Separator)), "..") {
			continue
		}
		if !filepath.IsAbs(root) {
			if len(workspaceRoots) == 0 || !filepath.IsLocal(root) || filepath.Dir(workspaceRoots[0]) == workspaceRoots[0] {
				continue
			}
			root = filepath.Join(workspaceRoots[0], root)
		}
		root = filepath.Clean(root)
		if filepath.Dir(root) != root && !slices.Contains(roots, root) {
			roots = append(roots, root)
		}
	}
	return roots
}

func (s *server) changeWorkspaceConfiguration(ctx context.Context, params json.RawMessage) error {
	var settings struct {
		Settings json.RawMessage `json:"settings"`
	}
	if json.Unmarshal(params, &settings) != nil || len(settings.Settings) == 0 {
		return nil
	}
	roots := configuredModuleRoots(s.roots, parseWorkspaceModuleRoots(settings.Settings))
	if slices.Equal(s.moduleRoots, roots) {
		return nil
	}
	s.moduleRoots = roots
	s.references = nil
	s.workspace = workspaceIndex{}
	s.diagnosticInputs = workspaceIndex{}
	if err := s.updateModuleRootWatchers(); err != nil {
		return err
	}
	return s.refreshDiagnostics(ctx, "", nil)
}
