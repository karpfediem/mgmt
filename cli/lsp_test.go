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

package cli_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/purpleidea/mgmt/cli"
	cliUtil "github.com/purpleidea/mgmt/cli/util"
	_ "github.com/purpleidea/mgmt/lang/gapi" // register the real lang frontend
	"github.com/purpleidea/mgmt/util"
)

func TestLSPCLI(t *testing.T) {
	const child = "mgmt-lsp-cli-test"
	if args := flag.Args(); len(args) > 0 && args[0] == child {
		err := cli.CLI(t.Context(), &cliUtil.Data{
			Program: "mgmt", Version: "test", Copying: "GPL", Args: args,
			Flags: cliUtil.Flags{Logf: func(format string, values ...interface{}) {
				fmt.Fprintf(os.Stderr, format+"\n", values...)
			}},
		})
		os.Exit(util.ExitCode(err))
	}

	run := func(t *testing.T, status int, stdin, envRoots string, args ...string) (string, string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		argv := append([]string{"-test.run=^TestLSPCLI$", "--", child, "lsp"}, args...)
		cmd := exec.CommandContext(ctx, os.Args[0], argv...)
		cmd.Env = append(os.Environ(), "MCL_MODULE_ROOTS="+envRoots)
		cmd.Stdin = strings.NewReader(stdin)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		stdout, err := cmd.Output()
		code := 0
		if err != nil {
			var exit *exec.ExitError
			if !errors.As(err, &exit) || ctx.Err() != nil {
				t.Fatalf("lsp %v: failed to run: %v (context: %v)", args, err, ctx.Err())
			}
			code = exit.ExitCode()
		}
		if code != status {
			t.Fatalf("lsp %v: exit %d (want %d): %v\nstdout: %s\nstderr: %s", args, code, status, err, stdout, &stderr)
		}
		return string(stdout), stderr.String()
	}

	t.Run("default stdio", func(t *testing.T) {
		const request = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`
		frame := fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(request), request)
		stdout, stderr := run(t, 0, frame, "")
		if stderr != "" || !strings.HasPrefix(stdout, "Content-Length: ") || !strings.Contains(stdout, `"positionEncoding":"utf-16"`) {
			t.Fatalf("want framed initialization response: stdout %q, stderr %q", stdout, stderr)
		}
	})

	root := t.TempDir()
	entry := filepath.Join(root, "file with space.mcl")
	uri := (&url.URL{Scheme: "file", Path: entry}).String()
	const broken = "\n$result = $not_defined\n"
	writeLSPCLIFile(t, entry, broken)

	t.Run("help", func(t *testing.T) {
		stdout, stderr := run(t, 0, "", "", "--help")
		if stderr != "" || !strings.Contains(stdout, "complete") || !strings.Contains(stdout, "validate") {
			t.Fatalf("missing subcommand help: stdout %q, stderr %q", stdout, stderr)
		}
	})
	t.Run("unsaved UTF-16 completion", func(t *testing.T) {
		stdout, stderr := run(t, 0, `file "é😀" { state => "exists", }`, "", "complete", "--uri="+uri, "--line", "0", "--character", "16")
		if stderr != "" {
			t.Fatalf("completion emitted stderr: %s", stderr)
		}
		checkLSPCLISuggestion(t, stdout, "state", "property", "state")
	})
	t.Run("editor diagnostic formats and status", func(t *testing.T) {
		stdout, stderr := run(t, 1, "", "", "validate", "--format", "json", entry)
		if stderr != "" {
			t.Fatalf("diagnostic status emitted stderr: %s", stderr)
		}
		type point struct{ Line, Character int }
		var diags []struct {
			Range           struct{ Start, End point }
			Severity        int
			Source, Message string
		}
		if err := json.Unmarshal([]byte(stdout), &diags); err != nil || len(diags) != 1 {
			t.Fatalf("want one JSON diagnostic: %v, output %q", err, stdout)
		}
		d := diags[0]
		if d.Severity != 1 || d.Source != "mgmt" || !strings.Contains(d.Message, "$not_defined") || d.Range.Start.Line != 1 || d.Range.End.Character <= d.Range.Start.Character {
			t.Fatalf("wrong compiler diagnostic: %+v", d)
		}
		stdout, stderr = run(t, 1, "", "", "validate", "--root-path=", "--", entry)
		wantText := fmt.Sprintf("%d:%d-%d:%d\terror\tmgmt\t%s\n", d.Range.Start.Line+1, d.Range.Start.Character+1, d.Range.End.Line+1, d.Range.End.Character+1, d.Message)
		if stdout != wantText || stderr != "" {
			t.Fatalf("want text diagnostic %q and no stderr: stdout %q, stderr %q", wantText, stdout, stderr)
		}
	})

	t.Run("invalid input", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			args    []string
			status  int
			message string
		}{
			{"absent URI", []string{"complete"}, 2, "--uri is required"},
			{"invalid column", []string{"complete", "--uri", uri, "--character", "not-a-number"}, 2, "--character"},
			{"unknown flag", []string{"complete", "--uri", uri, "--unknown"}, 2, "unknown argument"},
			{"absent module root value", []string{"validate", entry, "--module-root"}, 2, "missing value for --module-root"},
			{"invalid format", []string{"validate", "--format=xml", entry}, 2, `unsupported format "xml"`},
			{"extra file", []string{"validate", entry, entry}, 2, "too many positional arguments"},
			{"missing file", []string{"validate", filepath.Join(root, "missing.mcl")}, 1, "read file"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				stdout, stderr := run(t, tc.status, "", "", tc.args...)
				if stdout != "" || !strings.Contains(stderr, tc.message) {
					t.Fatalf("want no stdout and stderr containing %q: stdout %q, stderr %q", tc.message, stdout, stderr)
				}
			})
		}
	})

	t.Run("configured module roots", func(t *testing.T) {
		project := filepath.Join(root, "project")
		firstRoot := filepath.Join(root, "cache1")
		secondRoot := filepath.Join(project, "cache2")
		for _, module := range []struct{ root, name, export string }{
			{firstRoot, "first", "$value = \"first\"\n"},
			{secondRoot, "second", "$value = \"second\"\n"},
		} {
			modulePath := filepath.Join(module.root, "example.invalid", module.name)
			writeLSPCLIFile(t, filepath.Join(modulePath, "metadata.yaml"), "main: export.mcl\n")
			writeLSPCLIFile(t, filepath.Join(modulePath, "export.mcl"), module.export)
		}
		const imports = "import \"git://example.invalid/first\" as first\nimport \"git://example.invalid/second\" as second\n"
		program := filepath.Join(project, "main.mcl")
		writeLSPCLIFile(t, program, imports+"$result = [$first.value, $second.value]\n")
		stdout, stderr := run(t, 0, "", filepath.Join(root, "unused"), "validate", "--root-path", project, "--module-root", firstRoot, "--module-root=cache2", "--format=json", program)
		if stdout != "[]\n" || stderr != "" {
			t.Fatalf("did not load both explicit module roots: stdout %q, stderr %q", stdout, stderr)
		}

		programURI := (&url.URL{Scheme: "file", Path: program}).String()
		const line = "$result = $second.va"
		envRoots := strings.Join([]string{firstRoot, secondRoot}, string(os.PathListSeparator))
		stdout, stderr = run(t, 0, imports+line, envRoots, "complete", "--uri", programURI, "--line", "2", "--character", strconv.Itoa(len(line)))
		if stderr != "" {
			t.Fatalf("completion emitted stderr: %s", stderr)
		}
		checkLSPCLISuggestion(t, stdout, "value", "variable", "value")
	})
}

func writeLSPCLIFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0644); err != nil {
		t.Fatal(err)
	}
}

func checkLSPCLISuggestion(t *testing.T, stdout, label, kind, replacement string) {
	t.Helper()
	for _, line := range strings.Split(strings.TrimSuffix(stdout, "\n"), "\n") {
		fields := strings.Split(line, "\t")
		if len(fields) != 4 {
			t.Fatalf("want four base64 fields, got %q", line)
		}
		for i, field := range fields {
			data, err := base64.StdEncoding.DecodeString(field)
			if err != nil {
				t.Fatalf("invalid encoded field %q: %v", field, err)
			}
			fields[i] = string(data)
		}
		if fields[0] == label && fields[1] == kind && fields[3] == replacement {
			return
		}
	}
	t.Fatalf("no completion for %q (%s) with replacement %q in %q", label, kind, replacement, stdout)
}
