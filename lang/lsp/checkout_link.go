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
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"

	langutil "github.com/purpleidea/mgmt/lang/util"
	"golang.org/x/sys/unix"
)

const checkoutStatePrefix = ".mcl-local-checkout-"
const checkoutStateFile = "state.json"
const checkoutStateGlob = "**/" + checkoutStatePrefix + "*/" + checkoutStateFile

func checkoutStateDirectory(moduleDir string) string {
	sum := sha256.Sum256([]byte(filepath.Base(moduleDir)))
	return filepath.Join(filepath.Dir(moduleDir), checkoutStatePrefix+hex.EncodeToString(sum[:]))
}

type checkoutSelection struct {
	target    string
	boundary  string
	workspace string // empty for an unbound downloaded selection
}

func checkoutPrivate(info os.FileInfo) bool {
	return info.Mode().Perm()&0o077 == 0 && info.Sys().(*syscall.Stat_t).Uid == uint32(os.Geteuid())
}

func checkoutContains(root, name string) bool {
	return filepath.IsAbs(root) && (root == name || workspacePathWithin(root, name))
}

const checkoutApprovalDirectory = "mcl-lsp-checkout-approvals"

func checkoutApprovalKey(workspace, moduleDir, target string, link os.FileInfo) string {
	id := link.Sys().(*syscall.Stat_t)
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%s\x00%s\x00%d\x00%d", workspace, moduleDir, target, uint64(id.Dev), uint64(id.Ino))
	return hex.EncodeToString(h.Sum(nil))
}

// Match the standalone helper's private, identity-bound approval record.
// A repository-controlled receipt and anchor alone cannot authorize an
// arbitrary external directory.
func checkoutExternalApproved(workspace, moduleDir, target string, link os.FileInfo) bool {
	config, err := os.UserConfigDir()
	if err != nil || !filepath.IsAbs(config) || filepath.Clean(config) != config || filepath.Dir(config) == config {
		return false
	}
	dir := filepath.Join(config, checkoutApprovalDirectory)
	for _, tree := range []string{workspace, moduleDir, target} {
		if checkoutContains(tree, dir) || checkoutContains(dir, tree) {
			return false
		}
	}
	root, err := openGuardedRoot(dir)
	if err != nil {
		return false
	}
	defer root.Close()
	info, err := root.Stat(".")
	if err != nil || !checkoutPrivate(info) {
		return false
	}
	info, err = root.Lstat(checkoutApprovalKey(workspace, moduleDir, target, link))
	return err == nil && info.Mode().IsRegular() && checkoutPrivate(info) && info.Size() == 0
}

var (
	checkoutURLHostLabel = regexp.MustCompile(`^[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$`)
	checkoutURLPathPart  = regexp.MustCompile(`^[a-zA-Z0-9_.~-]+$`)
)

// Derive the exact cache location using the standalone downloader's layout.
// Neither the receipt nor a symlink can choose a different physical root.
func checkoutDownloadedTarget(moduleDir, moduleRoot, repository string) (string, string) {
	u, err := url.Parse(repository)
	if err != nil || u.String() != repository || u.Scheme != "https" || u.Host == "" ||
		u.User != nil || strings.ContainsAny(repository, "?#%") {
		return "", ""
	}
	host := u.Hostname()
	for label := range strings.SplitSeq(host, ".") {
		if !checkoutURLHostLabel.MatchString(label) {
			return "", ""
		}
	}
	if u.Host != host {
		port, err := strconv.ParseUint(u.Port(), 10, 16)
		if err != nil || port == 0 {
			return "", ""
		}
	}
	parts := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
	if strings.EqualFold(host, "github.com") && len(parts) != 2 {
		return "", ""
	}
	for i, part := range parts {
		if !checkoutURLPathPart.MatchString(part) || part == "." || part == ".." ||
			strings.EqualFold(part, ".git") || !strings.EqualFold(host, "github.com") && strings.HasSuffix(part, ".git") && i != len(parts)-1 {
			return "", ""
		}
	}
	imp, err := langutil.ParseImportName(repository)
	if err != nil || imp.IsLocal || imp.IsSystem || !filepath.IsLocal(imp.Path) {
		return "", ""
	}
	subdir, err := filepath.Rel(filepath.Join(moduleRoot, imp.Path), moduleDir)
	if err != nil || !filepath.IsLocal(subdir) {
		return "", ""
	}
	relative, err := filepath.Rel(moduleRoot, moduleDir)
	if err != nil {
		return "", ""
	}
	key := sha256.Sum256([]byte(repository + "\x00" + filepath.ToSlash(relative)))
	cache := filepath.Join(moduleRoot, ".mgmt", "downloads", hex.EncodeToString(key[:]))
	return filepath.Join(cache, subdir), cache
}

// Only the exact hardlinked lookup alias published by the helper may open
// physical compiler inputs outside the ordinary workspace policy.
func managedCheckoutMetadata(moduleDir, moduleRoot, workspace string) checkoutSelection {
	var denied checkoutSelection
	if !workspacePathWithin(moduleRoot, moduleDir) {
		return denied
	}
	parent, err := openGuardedRoot(filepath.Dir(moduleDir))
	if err != nil {
		return denied
	}
	defer parent.Close()
	name := filepath.Base(moduleDir)
	link, err := parent.Lstat(name)
	if err != nil || link.Mode()&os.ModeSymlink == 0 {
		return denied
	}
	target, err := parent.Readlink(name)
	if err != nil || !filepath.IsAbs(target) || filepath.Clean(target) != target || filepath.Dir(target) == target ||
		checkoutContains(target, moduleDir) || checkoutContains(moduleDir, target) {
		return denied
	}
	stateName := filepath.Base(checkoutStateDirectory(moduleDir))
	stateInfo, err := parent.Lstat(stateName)
	if err != nil || !stateInfo.IsDir() || !checkoutPrivate(stateInfo) {
		return denied
	}
	state, err := parent.OpenRoot(stateName)
	if err != nil {
		return denied
	}
	defer state.Close()
	if actual, err := state.Stat("."); err != nil || !os.SameFile(stateInfo, actual) {
		return denied
	}
	anchor, err := state.Lstat("link")
	if err != nil || !os.SameFile(link, anchor) {
		return denied
	}
	marker, err := state.OpenFile(checkoutStateFile, os.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW, 0)
	if err != nil {
		return denied
	}
	defer marker.Close()
	const maxMarkerSize = 64 << 10
	if info, err := marker.Stat(); err != nil || !info.Mode().IsRegular() || !checkoutPrivate(info) || info.Size() > maxMarkerSize {
		return denied
	}
	data, err := io.ReadAll(io.LimitReader(marker, maxMarkerSize+1))
	if err != nil || len(data) > maxMarkerSize {
		return denied
	}
	var record struct {
		Version         int    `json:"version"`
		ModuleDirectory string `json:"moduleDirectory"`
		LocalDirectory  string `json:"localDirectory"`
		TargetDirectory string `json:"targetDirectory"`
		Role            string `json:"role"`
		Workspace       string `json:"workspace"`
		Repository      string `json:"repository"`
		LinkDevice      uint64 `json:"linkDevice"`
		StagedDevice    uint64 `json:"stagedDevice"`
		StagedInode     uint64 `json:"stagedInode"`
		LinkInode       uint64 `json:"linkInode"`
	}
	id, ok := link.Sys().(*syscall.Stat_t)
	if err := json.Unmarshal(data, &record); err != nil || !ok || record.ModuleDirectory != moduleDir ||
		record.LinkDevice != uint64(id.Dev) || record.LinkInode != uint64(id.Ino) {
		return denied
	}
	selection := checkoutSelection{target: target, boundary: target}
	switch {
	case record.Version == 1:
		repository, err := url.Parse(record.Repository)
		if err != nil || repository.Scheme != "https" || repository.Host == "" || repository.Path == "" ||
			repository.User != nil || repository.RawQuery != "" || repository.Fragment != "" ||
			target != record.LocalDirectory || !checkoutContains(workspace, target) {
			return denied
		}
		selection.workspace, selection.boundary = workspace, workspace
	case record.Version == 2 && record.Role == "local":
		if target != record.TargetDirectory || workspace == "" || workspace != record.Workspace ||
			record.StagedDevice != 0 || record.StagedInode != 0 {
			return denied
		}
		if checkoutContains(workspace, target) {
			selection.boundary = workspace
		} else if !checkoutExternalApproved(workspace, moduleDir, target, link) {
			return denied
		}
		selection.workspace = workspace
	case record.Version == 2 && record.Role == "downloaded":
		expected, cacheRoot := checkoutDownloadedTarget(moduleDir, moduleRoot, record.Repository)
		if target != record.TargetDirectory || target != expected || record.Workspace != "" ||
			record.StagedDevice != 0 || record.StagedInode != 0 {
			return denied
		}
		selection.boundary = cacheRoot
	default:
		return denied
	}
	physical, err := openGuardedRoot(target)
	if err != nil {
		return denied
	}
	defer physical.Close()
	if current, err := parent.Lstat(name); err != nil || !os.SameFile(link, current) {
		return denied
	}
	return selection
}
