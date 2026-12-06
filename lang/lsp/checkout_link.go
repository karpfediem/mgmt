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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"syscall"

	"github.com/purpleidea/mgmt/lang/interfaces"
	"golang.org/x/sys/unix"
)

const checkoutStatePrefix = ".mcl-local-checkout-"
const checkoutStateFile = "state.json"
const checkoutStateGlob = "**/" + checkoutStatePrefix + "*/" + checkoutStateFile

func checkoutStateDirectory(moduleDir string) string {
	sum := sha256.Sum256([]byte(filepath.Base(moduleDir)))
	return filepath.Join(filepath.Dir(moduleDir), checkoutStatePrefix+hex.EncodeToString(sum[:]))
}

// managedCheckoutMetadata recognizes only the exact stage link published by
// mcl-lsp local-checkout. Other symlinks keep the normal workspace policy.
func managedCheckoutMetadata(moduleDir, workspaceRoot string) string {
	parent, err := openGuardedRoot(filepath.Dir(moduleDir))
	if err != nil {
		return ""
	}
	defer parent.Close()
	name := filepath.Base(moduleDir)
	link, err := parent.Lstat(name)
	if err != nil || link.Mode()&os.ModeSymlink == 0 {
		return ""
	}
	target, err := parent.Readlink(name)
	if err != nil || !filepath.IsAbs(target) || filepath.Clean(target) != target ||
		(target != workspaceRoot && !workspacePathWithin(workspaceRoot, target)) ||
		target == moduleDir || workspacePathWithin(target, moduleDir) || workspacePathWithin(moduleDir, target) {
		return ""
	}
	stateName := filepath.Base(checkoutStateDirectory(moduleDir))
	stateInfo, err := parent.Lstat(stateName)
	if err != nil || !stateInfo.IsDir() || stateInfo.Mode().Perm()&0o077 != 0 ||
		stateInfo.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return ""
	}
	state, err := parent.OpenRoot(stateName)
	if err != nil {
		return ""
	}
	defer state.Close()
	if actual, err := state.Stat("."); err != nil || !os.SameFile(stateInfo, actual) {
		return ""
	}
	anchor, err := state.Lstat("link")
	if err != nil || !os.SameFile(link, anchor) {
		return ""
	}
	marker, err := state.OpenFile(checkoutStateFile, os.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW, 0)
	if err != nil {
		return ""
	}
	defer marker.Close()
	const maxMarkerSize = 64 << 10
	if info, err := marker.Stat(); err != nil || !info.Mode().IsRegular() || info.Size() > maxMarkerSize {
		return ""
	}
	data, err := io.ReadAll(io.LimitReader(marker, maxMarkerSize+1))
	if err != nil || len(data) > maxMarkerSize {
		return ""
	}
	var record struct {
		Version         int    `json:"version"`
		ModuleDirectory string `json:"moduleDirectory"`
		LocalDirectory  string `json:"localDirectory"`
		Repository      string `json:"repository"`
		LinkDevice      uint64 `json:"linkDevice"`
		LinkInode       uint64 `json:"linkInode"`
	}
	id, ok := link.Sys().(*syscall.Stat_t)
	if err := json.Unmarshal(data, &record); err != nil || !ok || record.Version != 1 ||
		record.ModuleDirectory != moduleDir || record.LocalDirectory != target ||
		record.LinkDevice != uint64(id.Dev) || record.LinkInode != uint64(id.Ino) {
		return ""
	}
	repository, err := url.Parse(record.Repository)
	if err != nil || repository.Scheme != "https" || repository.Host == "" || repository.Path == "" ||
		repository.User != nil || repository.RawQuery != "" || repository.Fragment != "" {
		return ""
	}
	physical, err := openGuardedRoot(target)
	if err != nil {
		return ""
	}
	defer physical.Close()
	if info, err := physical.Lstat(interfaces.MetadataFilename); err != nil || !info.Mode().IsRegular() {
		return ""
	}
	if current, err := parent.Lstat(name); err != nil || !os.SameFile(link, current) {
		return ""
	}
	return filepath.Join(target, interfaces.MetadataFilename)
}
