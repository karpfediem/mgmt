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
	"log"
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
	const debugEnv = "MGMT_LSP_DEBUG"
	const child = "mgmt-lsp-cli-test"
	if args := flag.Args(); len(args) > 0 && args[0] == child {
		cliUtil.LogSetup(false)
		err := cli.CLI(t.Context(), &cliUtil.Data{
			Program: "mgmt", Version: "test", Copying: "GPL", Args: args,
			Flags: cliUtil.Flags{Logf: log.Printf},
		})
		os.Exit(util.ExitCode(err))
	}

	t.Setenv(debugEnv, "")

	run := func(t *testing.T, status int, stdin, modulePath string, args ...string) (string, string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		argv := append([]string{"-test.run=^TestLSPCLI$", "--", child, "lsp"}, args...)
		cmd := exec.CommandContext(ctx, os.Args[0], argv...)
		cmd.Env = append(os.Environ(), "MGMT_MODULE_PATH="+modulePath)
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

	t.Run("stdio logging", func(t *testing.T) {
		const (
			initializeID = "private-initialize-id"
			unknownID    = "private-unknown-id"
			shutdownID   = "private-shutdown-id"
			uriMarker    = "private-document-uri"
			documentURI  = "untitled:" + uriMarker
			bufferMarker = "private_buffer_text"
			paramsMarker = "private-params-value"
			methodMarker = "experimental/private-method"
		)
		var stdin strings.Builder
		for _, body := range []string{
			`{"jsonrpc":"2.0","id":"` + initializeID + `","method":"initialize","params":{"initializationOptions":{"secret":"` + paramsMarker + `"}}}`,
			`{"jsonrpc":"2.0","method":"textDocument/didOpen","params":{"textDocument":{"uri":"` + documentURI + `","version":1,"text":"$` + bufferMarker + ` = true\n@"}}}`,
			`{"jsonrpc":"2.0","id":"` + unknownID + `","method":"` + methodMarker + `\nforged log entry","params":{"secret":"` + paramsMarker + `"}}`,
			`{"jsonrpc":"2.0","id":"` + shutdownID + `","method":"shutdown"}`,
			`{"jsonrpc":"2.0","method":"exit"}`,
		} {
			fmt.Fprintf(&stdin, "Content-Length: %d\r\n\r\n%s", len(body), body)
		}

		for _, tc := range []struct {
			name, env string
			args      []string
			debug     bool
		}{
			{name: "default"},
			{name: "flag", args: []string{"--debug"}, debug: true},
			{name: "environment", env: "true", debug: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Setenv(debugEnv, tc.env)
				stdout, stderr := run(t, 0, stdin.String(), "", tc.args...)
				replies := readLSPCLIMessages(t, stdout)
				if len(replies) != 4 {
					t.Fatalf("want initialize, diagnostics, method error, and shutdown: stdout %q", stdout)
				}
				var initialized struct {
					Capabilities struct{ PositionEncoding string }
				}
				if err := json.Unmarshal(replies[0].Result, &initialized); err != nil ||
					replies[0].ID != initializeID || replies[0].Error != nil || initialized.Capabilities.PositionEncoding != "utf-16" {
					t.Fatalf("wrong initialize response: %v, stdout %q", err, stdout)
				}
				var published struct {
					URI         string
					Diagnostics []struct{ Message string }
				}
				if err := json.Unmarshal(replies[1].Params, &published); err != nil ||
					replies[1].Method != "textDocument/publishDiagnostics" || published.URI != documentURI ||
					len(published.Diagnostics) != 1 || published.Diagnostics[0].Message == "" {
					t.Fatalf("wrong diagnostic notification: %v, stdout %q", err, stdout)
				}
				if reply := replies[2]; reply.ID != unknownID || reply.Error == nil || reply.Error.Code != -32601 {
					t.Fatalf("want method-not-found response: stdout %q", stdout)
				}
				if reply := replies[3]; reply.ID != shutdownID || reply.Error != nil || string(reply.Result) != "null" {
					t.Fatalf("want successful shutdown after protocol error: stdout %q", stdout)
				}
				for _, secret := range []string{bufferMarker, paramsMarker, methodMarker, "forged log entry", "lsp: "} {
					if strings.Contains(stdout, secret) {
						t.Errorf("stdout contains non-protocol data %q: %q", secret, stdout)
					}
				}
				if !tc.debug {
					if stderr != "" {
						t.Errorf("default stdio emitted stderr: %q", stderr)
					}
					return
				}
				for _, event := range []string{
					"lsp: session started",
					"lsp: request initialize",
					"lsp: notification textDocument/didOpen",
					"lsp: protocol error -32601",
					"lsp: session stopped",
				} {
					if !strings.Contains(stderr, event+"\n") {
						t.Errorf("missing event %q in stderr: %q", event, stderr)
					}
				}
				// IDs and diagnostic URIs belong in their protocol fields, not logs.
				for _, secret := range []string{
					initializeID, unknownID, shutdownID, uriMarker, bufferMarker, paramsMarker,
					methodMarker, "forged log entry", published.Diagnostics[0].Message,
				} {
					if strings.Contains(stderr, secret) {
						t.Errorf("stderr contains private protocol data %q: %q", secret, stderr)
					}
				}
			})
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
		t.Setenv(debugEnv, "true")
		stdout, stderr := run(t, 0, `file "é😀" { state => "exists", }`, "", "--debug", "complete", "--uri="+uri, "--line", "0", "--character", "16")
		if stderr != "" {
			t.Fatalf("completion emitted stderr: %s", stderr)
		}
		checkLSPCLISuggestion(t, stdout, "state", "property", "state")
	})
	t.Run("editor diagnostic formats and status", func(t *testing.T) {
		t.Setenv(debugEnv, "true")
		stdout, stderr := run(t, 1, "", "", "--debug", "validate", "--format", "json", entry)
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
		stdout, stderr = run(t, 1, "", "", "--debug", "validate", "--root-path=", "--", entry)
		wantText := fmt.Sprintf("%d:%d-%d:%d\terror\tmgmt\t%s\n", d.Range.Start.Line+1, d.Range.Start.Character+1, d.Range.End.Line+1, d.Range.End.Character+1, d.Message)
		if stdout != wantText || stderr != "" {
			t.Fatalf("want text diagnostic %q and no stderr: stdout %q, stderr %q", wantText, stdout, stderr)
		}
	})
	t.Run("advisory diagnostics do not fail validation", func(t *testing.T) {
		const text = "import \"fmt\"\n$result = 42/0\nprint [fmt.printf(\"%f\", $result)] {}\n"
		path := filepath.Join(root, "prediction.mcl")
		writeLSPCLIFile(t, path, text)
		stdout, stderr := run(t, 0, "", "", "validate", "--format=json", path)
		var diags []struct {
			Severity        int
			Source, Message string
		}
		if err := json.Unmarshal([]byte(stdout), &diags); err != nil || len(diags) != 1 || diags[0].Severity != 2 || diags[0].Source != "mgmt" || !strings.Contains(diags[0].Message, "divide by zero") || stderr != "" {
			t.Fatalf("want one JSON warning and no stderr: %v, stdout %q, stderr %q", err, stdout, stderr)
		}
		stdout, stderr = run(t, 0, "", "", "validate", path)
		const wantText = "2:11-2:15\twarning\tmgmt\t"
		if !strings.HasPrefix(stdout, wantText) || !strings.Contains(stdout, "divide by zero") || stderr != "" {
			t.Fatalf("want text warning at the division and no stderr: stdout %q, stderr %q", stdout, stderr)
		}

		// The possible runtime problem must not mask a real compiler error.
		writeLSPCLIFile(t, path, text+"print \"invalid\" { msg => $result, }\n")
		stdout, stderr = run(t, 1, "", "", "validate", "--format=json", path)
		if err := json.Unmarshal([]byte(stdout), &diags); err != nil || len(diags) != 1 || diags[0].Severity != 1 || !strings.Contains(diags[0].Message, "type error") || stderr != "" {
			t.Fatalf("want only the JSON compiler error and no stderr: %v, stdout %q, stderr %q", err, stdout, stderr)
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
			{"removed module root flag", []string{"validate", entry, "--module-root=modules"}, 2, "unknown argument"},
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

	t.Run("module path", func(t *testing.T) {
		project := filepath.Join(root, "project")
		program := filepath.Join(project, "src", "main.mcl")
		runtimeRoot := filepath.Join(root, "mgmt"+string(os.PathListSeparator)+"cache")
		legacyEnvPath := filepath.Join(root, "legacy-cache")
		const module = "example.invalid/component"
		for _, fixture := range []struct{ root, value string }{
			{filepath.Join(project, "modules"), "$enabled = true\n"},
			{filepath.Join(project, "src", "modules"), "$enabled = \"wrong type\"\n"},
			{runtimeRoot, "$enabled = true\n$override = true\n"},
			{legacyEnvPath, "$enabled = \"obsolete environment\"\n"},
		} {
			path := filepath.Join(fixture.root, module)
			writeLSPCLIFile(t, filepath.Join(path, "metadata.yaml"), "main: export.mcl\n")
			writeLSPCLIFile(t, filepath.Join(path, "export.mcl"), fixture.value)
		}
		const imports = "import \"git://" + module + "\" as component\n"
		writeLSPCLIFile(t, program, imports+"if $component.enabled {}\n")
		t.Setenv("MCL_MODULE_ROOTS", legacyEnvPath)

		for _, tc := range []struct {
			name, modulePath, rootPath, diagnostic string
		}{
			{name: "explicit workspace default", rootPath: project},
			{name: "file parent default", diagnostic: "type error"},
			{name: "one absolute path with list separator", modulePath: runtimeRoot, rootPath: project},
			{name: "relative override ignored", modulePath: filepath.Base(runtimeRoot), rootPath: project},
			{name: "missing override does not fall back", modulePath: filepath.Join(root, "missing"), rootPath: project, diagnostic: "remote import of"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				args := []string{"validate", "--format=json"}
				if tc.rootPath != "" {
					args = append(args, "--root-path", tc.rootPath)
				}
				status := 0
				if tc.diagnostic != "" {
					status = 1
				}
				stdout, stderr := run(t, status, "", tc.modulePath, append(args, program)...)
				if stderr != "" || status == 0 && stdout != "[]\n" || status == 1 && !strings.Contains(stdout, tc.diagnostic) {
					t.Fatalf("unexpected diagnostics: stdout %q, stderr %q", stdout, stderr)
				}
			})
		}

		programURI := (&url.URL{Scheme: "file", Path: program}).String()
		const line = "$result = $component.over"
		stdout, stderr := run(t, 0, imports+line, runtimeRoot, "complete", "--uri", programURI, "--line", "1", "--character", strconv.Itoa(len(line)))
		if stderr != "" {
			t.Fatalf("completion emitted stderr: %s", stderr)
		}
		checkLSPCLISuggestion(t, stdout, "override", "variable", "override")
	})
}

type lspCLIMessage struct {
	JSONRPC string `json:"jsonrpc"`
	ID      string
	Result  json.RawMessage
	Method  string
	Params  json.RawMessage
	Error   *struct{ Code int }
}

func readLSPCLIMessages(t *testing.T, stdout string) []lspCLIMessage {
	t.Helper()
	var replies []lspCLIMessage
	for stdout != "" {
		header, body, found := strings.Cut(stdout, "\r\n\r\n")
		length, ok := strings.CutPrefix(header, "Content-Length: ")
		n, err := strconv.Atoi(length)
		if !found || !ok || err != nil || n <= 0 || n > len(body) {
			t.Fatalf("invalid LSP frame: %q", stdout)
		}
		var reply lspCLIMessage
		if err := json.Unmarshal([]byte(body[:n]), &reply); err != nil || reply.JSONRPC != "2.0" {
			t.Fatalf("invalid JSON-RPC message: %v, body %q", err, body[:n])
		}
		replies = append(replies, reply)
		stdout = body[n:]
	}
	return replies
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
	found := false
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
			found = true
		}
	}
	if !found {
		t.Fatalf("no completion for %q (%s) with replacement %q in %q", label, kind, replacement, stdout)
	}
}
