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
	"encoding/json"
	"fmt"
	"slices"
	"testing"
)

func TestServeSemanticTokensNegotiation(t *testing.T) {
	const uri = "untitled:Semantic"
	for _, tt := range []struct {
		name     string
		requests string
		types    string
		formats  string
		want     bool
	}{
		{"full options", `{"full":{"delta":true},"range":true}`, `["unknown","keyword","variable"]`, `["future","relative"]`, true},
		{"range only", `{"range":true}`, `["keyword"]`, `["relative"]`, false},
		{"full false", `{"full":false}`, `["keyword"]`, `["relative"]`, false},
		{"unsupported types", `{"full":true}`, `["unknown"]`, `["relative"]`, false},
		{"unsupported format", `{"full":true}`, `["keyword"]`, `["future"]`, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			params := fmt.Sprintf(`{"capabilities":{"general":{"positionEncodings":["utf-8"]},"textDocument":{"semanticTokens":{"requests":%s,"tokenTypes":%s,"tokenModifiers":["deprecated"],"formats":%s}}}}`, tt.requests, tt.types, tt.formats)
			replies := serveReferenceSessionWithParams(t, params,
				openReferenceDocument(uri, 1, "$value = \"disk\"\ncollect cloud:bucket $value {}"),
				semanticQuery("full", "full", uri),
				semanticQuery("range", "range", uri),
				semanticQuery("delta", "full/delta", uri),
			)
			capabilities := readSemanticCapabilities(t, replies["init"])
			checkRPCError(t, replies["range"], `"range"`, -32601)
			checkRPCError(t, replies["delta"], `"delta"`, -32601)
			if !tt.want {
				if capabilities.Tokens != nil {
					t.Fatalf("advertised unnegotiated semantic tokens: %+v", capabilities.Tokens)
				}
				checkRPCError(t, replies["full"], `"full"`, -32601)
				return
			}
			provider := capabilities.Tokens
			if capabilities.PositionEncoding != "utf-16" || provider == nil || string(provider.Full) != "true" || provider.Range != nil {
				t.Fatalf("expected UTF-16 full-only semantic tokens, got %+v: %s", capabilities, replies["init"].Result)
			}
			types, modifiers := provider.Legend.TokenTypes, provider.Legend.TokenModifiers
			if len(types) != 2 || !slices.Contains(types, "keyword") || !slices.Contains(types, "variable") ||
				modifiers == nil || len(modifiers) != 0 {
				t.Fatalf("legend must contain only mutually supported types and modifiers: %+v", provider.Legend)
			}
			got := readSemanticTokens(t, replies["full"], provider.Legend)
			want := []semanticWireToken{{0, 1, 5, "variable"}, {1, 0, 7, "keyword"}, {1, 22, 5, "variable"}}
			if !slices.Equal(got, want) {
				t.Fatalf("got %v, want %v", got, want)
			}
		})
	}
}

func TestServeSemanticTokensRoles(t *testing.T) {
	const uri = "untitled:SemanticRoles"
	const source = `func fallback() { "none" }
$place = $record->name
collect cloud:bucket "é😀" {}
net:route "gateway" {}`
	replies := serveReferenceSessionWithParams(t, semanticInitParams(`["class","function","keyword","namespace","property","string","variable"]`),
		openReferenceDocument(uri, 1, source),
		semanticQuery("full", "full", uri),
	)
	legend := requestedSemanticLegend(t, replies["init"])
	got := readSemanticTokens(t, replies["full"], legend)
	for _, want := range []semanticWireToken{
		{0, 5, 8, "function.definition"},
		{1, 1, 5, "variable.declaration"},
		{1, 10, 6, "variable"},
		{1, 18, 4, "property"},
		{2, 0, 7, "keyword"},
		{2, 8, 5, "namespace"},
		{2, 14, 6, "class"},
		{2, 21, 5, "string"},
		{3, 0, 3, "namespace"},
		{3, 4, 5, "class"},
	} {
		if !slices.Contains(got, want) {
			t.Errorf("missing %+v in %v", want, got)
		}
	}
}

func TestServeSemanticTokensUTF16AndMultiline(t *testing.T) {
	const uri = "untitled:WideTokens"
	const source = "$record = [\"é😀\", \"next\", \"line\r\n\nlast\"]"
	replies := serveReferenceSessionWithParams(t, semanticInitParams(`["string"]`),
		openReferenceDocument(uri, 1, source),
		semanticQuery("full", "full", uri),
	)
	got := readSemanticTokens(t, replies["full"], requestedSemanticLegend(t, replies["init"]))
	want := []semanticWireToken{
		{0, 11, 5, "string"},
		{0, 18, 6, "string"},
		{0, 26, 5, "string"},
		{2, 0, 5, "string"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestServeSemanticTokensRecoverAndFollowOverlay(t *testing.T) {
	const uri = "untitled:BrokenTokens"
	// A lexical error on the previous line must not make contextual
	// roles in the collect statement disappear.
	replies := serveReferenceSessionWithParams(t, semanticInitParams(`["class","namespace"]`),
		semanticQuery("unopened", "full", uri),
		openReferenceDocument(uri, 1, "@\ncollect cloud:bucket \"disk\" {}"),
		semanticQuery("initial", "full", uri),
		changeReferenceDocument(uri, 1, `bogus "stale" {}`),
		fmt.Sprintf(`{"jsonrpc":"2.0","method":"textDocument/didChange","params":{"textDocument":{"uri":%q,"version":2},"contentChanges":[{"range":{"start":{"line":1,"character":8},"end":{"line":1,"character":13}},"text":"private"}]}}`, uri),
		semanticQuery("ignored-edits", "full", uri),
		changeReferenceDocument(uri, 2, `net:route "gateway" {}`),
		semanticQuery("updated", "full", uri),
		fmt.Sprintf(`{"jsonrpc":"2.0","method":"textDocument/didClose","params":{"textDocument":{"uri":%q}}}`, uri),
		semanticQuery("closed", "full", uri),
		semanticQuery("missing-uri", "full", ""),
	)
	legend := requestedSemanticLegend(t, replies["init"])
	initial := []semanticWireToken{{1, 8, 5, "namespace"}, {1, 14, 6, "class"}}
	for _, tt := range []struct {
		id   string
		want []semanticWireToken
	}{
		{"unopened", nil},
		{"initial", initial},
		{"ignored-edits", initial},
		{"updated", []semanticWireToken{{0, 0, 3, "namespace"}, {0, 4, 5, "class"}}},
		{"closed", nil},
	} {
		if got := readSemanticTokens(t, replies[tt.id], legend); !slices.Equal(got, tt.want) {
			t.Errorf("%s: got %v, want %v", tt.id, got, tt.want)
		}
	}
	checkRPCError(t, replies["missing-uri"], `"missing-uri"`, -32602)
}

func semanticInitParams(types string) string {
	return fmt.Sprintf(`{"capabilities":{"textDocument":{"semanticTokens":{"requests":{"full":true},"tokenTypes":%s,"tokenModifiers":["definition","declaration"],"formats":["relative"]}}}}`, types)
}

func semanticQuery(id, kind, uri string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":%q,"method":"textDocument/semanticTokens/%s","params":{"textDocument":{"uri":%q}}}`, id, kind, uri)
}

type semanticTestCapabilities struct {
	PositionEncoding string `json:"positionEncoding"`
	Tokens           *struct {
		Full   json.RawMessage      `json:"full"`
		Range  json.RawMessage      `json:"range"`
		Legend semanticTokensLegend `json:"legend"`
	} `json:"semanticTokensProvider"`
}

func readSemanticCapabilities(t *testing.T, reply testReply) semanticTestCapabilities {
	t.Helper()
	var init struct {
		Capabilities semanticTestCapabilities `json:"capabilities"`
	}
	if err := json.Unmarshal(reply.Result, &init); reply.Error != nil || err != nil {
		t.Fatalf("unexpected initialize response: %+v, decode error: %v", reply, err)
	}
	return init.Capabilities
}

func requestedSemanticLegend(t *testing.T, reply testReply) semanticTokensLegend {
	t.Helper()
	capabilities := readSemanticCapabilities(t, reply)
	if capabilities.Tokens == nil {
		t.Fatalf("server did not advertise requested semantic tokens: %s", reply.Result)
	}
	return capabilities.Tokens.Legend
}

type semanticWireToken struct {
	line, start, length uint32
	role                string
}

func readSemanticTokens(t *testing.T, reply testReply, legend semanticTokensLegend) []semanticWireToken {
	t.Helper()
	var result struct {
		Data []uint32 `json:"data"`
	}
	if err := json.Unmarshal(reply.Result, &result); reply.Error != nil || err != nil || result.Data == nil || len(result.Data)%5 != 0 {
		t.Fatalf("unexpected semantic token response %s (RPC error: %+v, decode error: %v)", reply.Result, reply.Error, err)
	}
	var tokens []semanticWireToken
	var line, start, previousEnd uint32
	for i := 0; i < len(result.Data); i += 5 {
		lineDelta, startDelta := result.Data[i], result.Data[i+1]
		length, kind, modifiers := result.Data[i+2], result.Data[i+3], result.Data[i+4]
		if lineDelta == 0 {
			start += startDelta
			if start < previousEnd {
				t.Fatalf("overlapping tokens on line %d: start %d, previous end %d", line, start, previousEnd)
			}
		} else {
			line += lineDelta
			start = startDelta
		}
		if length == 0 || kind >= uint32(len(legend.TokenTypes)) || modifiers>>len(legend.TokenModifiers) != 0 {
			t.Fatalf("invalid token %v for legend %+v", result.Data[i:i+5], legend)
		}
		role := legend.TokenTypes[kind]
		for bit, modifier := range legend.TokenModifiers {
			if modifiers&(1<<bit) != 0 {
				role += "." + modifier
			}
		}
		tokens = append(tokens, semanticWireToken{line, start, length, role})
		previousEnd = start + length
	}
	return tokens
}
