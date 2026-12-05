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
// to the original author, James Shubin, additional permission to update this
// additional permission if he deems it necessary to achieve the goals of this
// additional permission.

package lsp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

const mgmtSourceDirEnv = "MGMT_SOURCE_DIR"

func goDefinitionRoot() string {
	value := strings.TrimSpace(os.Getenv(mgmtSourceDirEnv))
	if value == "" {
		return ""
	}
	root, err := filepath.Abs(value)
	if err != nil || filepath.Dir(root) == root {
		return ""
	}
	return root
}

// goCatalogDefinition tries only paths indexed by the selected declaration.
// All positions are from the same file bytes as the catalogue's fingerprints.
func goCatalogDefinition(ctx context.Context, rootPath string, target docTarget) any {
	if ctx.Err() != nil || rootPath == "" || target.kind == docRelationship || (target.Field == nil && target.Resource == nil && target.Symbol == nil && target.Module == nil) {
		return nil
	}
	root, err := openGuardedRoot(rootPath)
	if err != nil {
		return nil
	}
	defer root.Close()

	switch {
	case target.Field != nil:
		return goCatalogLocation(root, target.Field.SourceFile, target.Field.SourceLine)
	case target.Resource != nil:
		return goCatalogLocation(root, target.Resource.SourceFile, target.Resource.SourceLine)
	case target.Symbol != nil:
		return goCatalogLocation(root, target.Symbol.SourceFile, target.Symbol.SourceLine)
	}
	// Use a representative member for the module itself. A source tree may
	// have only some of the module's files; try each indexed file at most once.
	tried := make(map[string]bool)
	for _, symbol := range target.Module.Symbols {
		if ctx.Err() != nil {
			return nil
		}
		if symbol.SourceLine < 1 || tried[symbol.SourceFile] {
			continue
		}
		tried[symbol.SourceFile] = true
		if loc := goCatalogLocation(root, symbol.SourceFile, symbol.SourceLine); loc != nil {
			return loc
		}
	}
	return nil
}

func goCatalogLocation(root *os.Root, sourceFile string, sourceLine int) any {
	want := nativeCatalog().Hashes[sourceFile]
	if sourceLine < 1 || len(want) != sha256.Size*2 {
		return nil
	}
	relative, err := filepath.Localize(sourceFile)
	if err != nil {
		return nil
	}
	info, err := root.Lstat(relative)
	if err != nil || !info.Mode().IsRegular() || info.Size() > workspaceMaxSourceSize {
		return nil
	}
	// Even a file substituted after Lstat must stay inside the explicit
	// root, not be a symlink, and not block on a FIFO.
	f, err := root.OpenFile(relative, os.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil
	}
	defer f.Close()
	actual, err := f.Stat()
	if err != nil || !actual.Mode().IsRegular() || !os.SameFile(info, actual) {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(f, workspaceMaxSourceSize+1))
	if err != nil || len(data) > workspaceMaxSourceSize {
		return nil
	}
	digest := sha256.Sum256(data)
	var encoded [sha256.Size * 2]byte
	hex.Encode(encoded[:], digest[:])
	if string(encoded[:]) != want {
		return nil
	}
	for line := 1; line < sourceLine; line++ {
		_, rest, found := bytes.Cut(data, []byte{'\n'})
		if !found {
			return nil
		}
		data = rest
	}
	line, _, _ := bytes.Cut(data, []byte{'\n'})
	line = bytes.TrimSuffix(line, []byte{'\r'})
	if len(line) == 0 {
		return nil
	}
	start := position{Line: sourceLine - 1}
	end := advancePosition(string(line), 0, len(line), start)
	uri := (&url.URL{Scheme: "file", Path: filepath.ToSlash(filepath.Join(root.Name(), relative))}).String()
	return location{URI: uri, Range: sourceRange{Start: start, End: end}}
}
