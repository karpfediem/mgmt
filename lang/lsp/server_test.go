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
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"testing"
)

func TestServeLifecycle(t *testing.T) {
	var in, out bytes.Buffer
	for _, body := range []string{
		`{"jsonrpc":"2.0","id":"early","method":"textDocument/hover"}`,
		`{"jsonrpc":"2.0","id":"setup","method":"initialize","params":{"capabilities":{}}}`,
		`{"jsonrpc":"2.0","method":"initialized","params":{}}`,
		`{"jsonrpc":"2.0","method":"textDocument/didOpen","params":{"textDocument":{"uri":"untitled:MCL","languageId":"mcl","version":1,"text":"$x = \"é😀\" @"}}}`,
		`{"jsonrpc":"2.0","method":"textDocument/didChange","params":{"textDocument":{"uri":"untitled:MCL","version":2},"contentChanges":[{"range":{"start":{"line":0,"character":0},"end":{"line":0,"character":0}},"text":""}]}}`,
		`{"jsonrpc":"2.0","method":"textDocument/didChange","params":{"textDocument":{"uri":"untitled:MCL","version":2},"contentChanges":[{"text":"import \"missing-module\"\npanic(\"do not run this\")"}]}}`,
		`{"jsonrpc":"2.0","method":"textDocument/didChange","params":{"textDocument":{"uri":"untitled:MCL","version":1},"contentChanges":[{"text":"@"}]}}`,
		`{"jsonrpc":"2.0","method":"textDocument/didChange","params":{"textDocument":{"uri":"untitled:MCL","version":3},"contentChanges":[{"text":"@"}]}}`,
		`{"jsonrpc":"2.0","method":"textDocument/didClose","params":{"textDocument":{"uri":"untitled:MCL"}}}`,
		`{"jsonrpc":"2.0","method":"textDocument/didChange","params":{"textDocument":{"uri":"untitled:MCL","version":4},"contentChanges":[{"text":"@"}]}}`,
		`{"jsonrpc":"2.0","method":"experimental/notification"}`,
		`{"jsonrpc":"2.0","id":9007199254740993,"method":"textDocument/hover"}`,
		`{"jsonrpc":"2.0","id":5,"method":"shutdown"}`,
		`{"jsonrpc":"2.0","id":6,"method":"textDocument/hover"}`,
		`{"jsonrpc":"2.0","method":"textDocument/didOpen","params":{"textDocument":{"uri":"untitled:MCL","version":1,"text":"@"}}}`,
		`{"jsonrpc":"2.0","method":"exit"}`,
	} {
		fmt.Fprintf(&in, "Content-Length: %d\r\n\r\n%s", len(body), body)
	}
	in.WriteString("unread after exit")
	if err := Serve(context.Background(), &in, &out); err != nil {
		t.Fatal(err)
	}

	replies := testReplies(t, &out)
	if len(replies) != 9 {
		t.Fatalf("got %d replies, want 9: %+v", len(replies), replies)
	}
	checkRPCError(t, replies[0], `"early"`, -32002)

	var init struct {
		Capabilities struct {
			PositionEncoding string `json:"positionEncoding"`
			TextDocumentSync struct {
				OpenClose bool `json:"openClose"`
				Change    int  `json:"change"`
			} `json:"textDocumentSync"`
		} `json:"capabilities"`
	}
	if err := json.Unmarshal(replies[1].Result, &init); err != nil {
		t.Fatalf("initialize result: %v", err)
	}
	if string(replies[1].ID) != `"setup"` || init.Capabilities.PositionEncoding != "utf-16" ||
		!init.Capabilities.TextDocumentSync.OpenClose || init.Capabilities.TextDocumentSync.Change != 1 {
		t.Fatalf("unexpected initialize response: %+v", replies[1])
	}

	open := checkDiagnostics(t, replies[2], "untitled:MCL", "1")
	if len(open) != 1 || open[0].Range != (sourceRange{Start: position{0, 11}, End: position{0, 12}}) ||
		open[0].Severity != 1 || !strings.Contains(open[0].Message, "unrecognized") {
		t.Fatalf("unexpected open diagnostics: %+v", open)
	}
	if fixed := checkDiagnostics(t, replies[3], "untitled:MCL", "2"); len(fixed) != 0 {
		t.Fatalf("valid program should clear diagnostics: %+v", fixed)
	}
	if broken := checkDiagnostics(t, replies[4], "untitled:MCL", "3"); len(broken) != 1 {
		t.Fatalf("invalid edit should publish a diagnostic: %+v", broken)
	}
	if closed := checkDiagnostics(t, replies[5], "untitled:MCL", ""); len(closed) != 0 {
		t.Fatalf("close should clear diagnostics: %+v", closed)
	}
	checkRPCError(t, replies[6], "9007199254740993", -32601)
	if string(replies[7].ID) != "5" || string(replies[7].Result) != "null" || replies[7].Error != nil {
		t.Fatalf("unexpected shutdown response: %+v", replies[7])
	}
	checkRPCError(t, replies[8], "6", -32600)
}

func TestServeRejectsMalformedMessages(t *testing.T) {
	var in, out bytes.Buffer
	for _, body := range []string{
		`{"jsonrpc":`,
		`[]`,
		`{"jsonrpc":"2.0","id":false,"method":"initialize"}`,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":null}`,
		`{"jsonrpc":"2.0","id":2,"method":"initialize","params":{}}`,
	} {
		fmt.Fprintf(&in, "content-length: %d\r\nContent-Type: application/vscode-jsonrpc; charset=utf-8\r\n\r\n%s", len(body), body)
	}
	if err := Serve(context.Background(), &in, &out); err != nil {
		t.Fatal(err)
	}
	replies := testReplies(t, &out)
	if len(replies) != 5 {
		t.Fatalf("got %d replies, want 5: %+v", len(replies), replies)
	}
	checkRPCError(t, replies[0], "null", -32700)
	checkRPCError(t, replies[1], "null", -32600)
	checkRPCError(t, replies[2], "null", -32600)
	checkRPCError(t, replies[3], "1", -32602)
	if string(replies[4].ID) != "2" || replies[4].Error != nil || len(replies[4].Result) == 0 {
		t.Fatalf("valid request should succeed after invalid messages: %+v", replies[4])
	}
}

func TestServeRejectsBrokenTransport(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
		trunc bool
	}{
		{"partial header", "Content-Leng", "reading LSP header", true},
		{"no separator", "Content-Length: 1\r\n", "reading LSP header", true},
		{"empty body", "Content-Length: 1\r\n\r\n", "reading LSP body", true},
		{"partial body", "Content-Length: 5\r\n\r\n{}", "reading LSP body", true},
		{"duplicate length", "Content-Length: 1\r\nContent-Length: 1\r\n\r\n", "duplicate", false},
		{"missing length", "Content-Type: application/vscode-jsonrpc\r\n\r\n", "missing", false},
		{"negative length", "Content-Length: -1\r\n\r\n", "invalid", false},
		{"oversized length", fmt.Sprintf("Content-Length: %d\r\n\r\n", maxBodyBytes+1), "body too large", false},
		{"oversized header", strings.Repeat("Extra: field\r\n", maxHeaderBytes/14+1), "header too large", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer
			err := Serve(context.Background(), strings.NewReader(tt.input), &out)
			if err == nil || !strings.Contains(err.Error(), tt.want) || (tt.trunc && !errors.Is(err, io.ErrUnexpectedEOF)) {
				t.Fatalf("got %v, want %q (truncated: %t)", err, tt.want, tt.trunc)
			}
			if out.Len() != 0 {
				t.Fatalf("framing failures must not pollute stdout: %q", out.String())
			}
		})
	}
}

func TestServeExitWithoutShutdown(t *testing.T) {
	body := `{"jsonrpc":"2.0","method":"exit"}`
	in := strings.NewReader(fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(body), body))
	var out bytes.Buffer
	if err := Serve(context.Background(), in, &out); err == nil || out.Len() != 0 {
		t.Fatalf("exit without shutdown should return an error without a response, got %v and %q", err, out.String())
	}
}

type testReply struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *responseError  `json:"error"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

func testReplies(t *testing.T, out *bytes.Buffer) []testReply {
	t.Helper()
	var replies []testReply
	for out.Len() > 0 {
		header, err := out.ReadString('\n')
		const prefix = "Content-Length: "
		if err != nil || !strings.HasPrefix(header, prefix) || !strings.HasSuffix(header, "\r\n") {
			t.Fatalf("bad response header %q: %v", header, err)
		}
		length, err := strconv.Atoi(header[len(prefix) : len(header)-2])
		if err != nil || length < 0 {
			t.Fatalf("bad response length in %q", header)
		}
		if blank, err := out.ReadString('\n'); blank != "\r\n" || err != nil {
			t.Fatalf("bad response header separator %q: %v", blank, err)
		}
		body := out.Next(length)
		if len(body) != length {
			t.Fatalf("truncated response: got %d bytes, want %d", len(body), length)
		}
		var reply testReply
		if err := json.Unmarshal(body, &reply); err != nil || reply.JSONRPC != "2.0" {
			t.Fatalf("bad response body %q: %v", body, err)
		}
		replies = append(replies, reply)
	}
	return replies
}

func checkRPCError(t *testing.T, reply testReply, id string, code int) {
	t.Helper()
	if string(reply.ID) != id || len(reply.Result) != 0 || reply.Error == nil || reply.Error.Code != code {
		t.Fatalf("expected error %d for %s, got %+v", code, id, reply)
	}
}

func checkDiagnostics(t *testing.T, reply testReply, uri, version string) []diagnostic {
	t.Helper()
	if reply.Method != "textDocument/publishDiagnostics" || len(reply.ID) != 0 {
		t.Fatalf("expected diagnostics notification, got %+v", reply)
	}
	var params struct {
		URI         string          `json:"uri"`
		Version     json.RawMessage `json:"version"`
		Diagnostics []diagnostic    `json:"diagnostics"`
	}
	if err := json.Unmarshal(reply.Params, &params); err != nil {
		t.Fatal(err)
	}
	if params.URI != uri || string(params.Version) != version || params.Diagnostics == nil {
		t.Fatalf("unexpected diagnostics params: %s", reply.Params)
	}
	return params.Diagnostics
}
