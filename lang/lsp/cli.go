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
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// CompleteCLI reads the unsaved buffer from in and writes four tab-separated
// base64 fields per completion: label, kind, detail and replacement text. The
// cursor uses zero-based UTF-16 LSP coordinates.
func CompleteCLI(ctx context.Context, uri, rootPath string, moduleRoots []string, line, character int, in io.Reader, out io.Writer) error {
	path := documentPath(uri)
	if rootPath == "" && path != "" {
		rootPath = filepath.Dir(path)
	}
	s, err := newCLIServer(rootPath, moduleRoots)
	if err != nil {
		return err
	}
	text, err := readCLISource(in)
	if err != nil {
		return fmt.Errorf("read stdin: %w", err)
	}
	// Completion needs the current overlay, but does not publish diagnostics.
	s.documents[uri] = openDocument{path: path, text: text}
	items := s.complete(ctx, uri, position{Line: line, Character: character})
	if err := ctx.Err(); err != nil {
		return err
	}
	writer := bufio.NewWriter(out)
	for _, item := range items {
		if _, err := fmt.Fprintf(writer, "%s\t%s\t%s\t%s\n",
			encodeCLICompletionField(item.Label),
			encodeCLICompletionField(cliCompletionKind(item)),
			encodeCLICompletionField(item.Detail),
			encodeCLICompletionField(item.TextEdit.NewText),
		); err != nil {
			return fmt.Errorf("write stdout: %w", err)
		}
	}
	if err := writer.Flush(); err != nil {
		return fmt.Errorf("write stdout: %w", err)
	}
	return nil
}

// ValidateCLI reports the editor diagnostics for path without running the
// program. Its boolean result indicates whether any diagnostics were emitted.
func ValidateCLI(ctx context.Context, path, rootPath string, moduleRoots []string, jsonOutput bool, out io.Writer) (bool, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return false, fmt.Errorf("resolve path: %w", err)
	}
	if rootPath == "" {
		rootPath = filepath.Dir(path)
	}
	s, err := newCLIServer(rootPath, moduleRoots)
	if err != nil {
		return false, err
	}
	text, err := readCLIFile(path)
	if err != nil {
		return false, fmt.Errorf("read file: %w", err)
	}
	uri := (&url.URL{Scheme: "file", Path: path}).String()
	if err := s.updateDocument(ctx, uri, openDocument{path: inputPath(uri), text: text}); err != nil {
		return false, err
	}
	diagnostics := s.documents[uri].published
	if err := writeCLIDiagnostics(out, diagnostics, jsonOutput); err != nil {
		return false, fmt.Errorf("write stdout: %w", err)
	}
	return len(diagnostics) > 0, nil
}

func newCLIServer(rootPath string, moduleRoots []string) (*server, error) {
	s := &server{documents: make(map[string]openDocument, 1)}
	if rootPath != "" {
		root, err := filepath.Abs(rootPath)
		if err != nil {
			return nil, fmt.Errorf("resolve root path: %w", err)
		}
		s.roots = []string{root}
	}
	s.moduleRoots = configuredModuleRoots(s.roots, moduleRoots)
	return s, nil
}

func readCLIFile(path string) (string, error) {
	// Only the explicitly selected file is read here. Dependencies are read
	// through the editor's confined workspace input loader.
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW, 0)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%q is not a regular file", path)
	}
	return readCLISource(f)
}

func readCLISource(in io.Reader) (string, error) {
	data, err := io.ReadAll(io.LimitReader(in, workspaceMaxSourceSize+1))
	if err != nil {
		return "", err
	}
	if len(data) > workspaceMaxSourceSize {
		return "", fmt.Errorf("source exceeds %d bytes", workspaceMaxSourceSize)
	}
	return string(data), nil
}

func encodeCLICompletionField(field string) string {
	return base64.StdEncoding.EncodeToString([]byte(field))
}

func cliCompletionKind(item completionItem) string {
	switch item.Kind {
	case completionFunction:
		return "function"
	case completionVariable:
		return "variable"
	case completionClass:
		if item.Detail == "resource kind" {
			return "resource"
		}
		return "class"
	case completionModule, completionFile, completionFolder:
		return "module"
	case completionProperty:
		return "property"
	case completionKeyword:
		return "keyword"
	default:
		return "text"
	}
}

func writeCLIDiagnostics(out io.Writer, diagnostics []diagnostic, jsonOutput bool) error {
	if jsonOutput {
		if diagnostics == nil {
			diagnostics = []diagnostic{}
		}
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(diagnostics)
	}
	writer := bufio.NewWriter(out)
	for _, d := range diagnostics {
		if _, err := fmt.Fprintf(writer, "%d:%d-%d:%d\t%s\t%s\t%s\n",
			d.Range.Start.Line+1, d.Range.Start.Character+1,
			d.Range.End.Line+1, d.Range.End.Character+1,
			cliDiagnosticSeverity(d.Severity), d.Source, d.Message,
		); err != nil {
			return err
		}
	}
	return writer.Flush()
}

func cliDiagnosticSeverity(severity int) string {
	switch severity {
	case 1:
		return "error"
	case 2:
		return "warning"
	case 3:
		return "information"
	case 4:
		return "hint"
	default:
		return "unknown"
	}
}
