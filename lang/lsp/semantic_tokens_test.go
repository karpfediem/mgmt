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
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestServeSemanticTokensNegotiation(t *testing.T) {
	const uri = "untitled:Semantic"
	for _, tt := range []struct {
		name     string
		requests string
		types    string
		formats  string
		full     string
		ranged   string
		delta    bool
	}{
		{"full and range", `{"full":{"delta":true},"range":true}`, `["unknown","keyword","variable"]`, `["future","relative"]`, `{"delta":true}`, "true", true},
		{"full only", `{"full":true}`, `["unknown","keyword","variable"]`, `["relative"]`, "true", "", false},
		{"delta disabled", `{"full":{"delta":false},"range":false}`, `["unknown","keyword","variable"]`, `["relative"]`, "true", "", false},
		{"range only", `{"range":{}}`, `["unknown","keyword","variable"]`, `["relative"]`, "", "true", false},
		{"full false", `{"full":false}`, `["keyword"]`, `["relative"]`, "", "", false},
		{"unsupported types", `{"full":{"delta":true},"range":true}`, `["unknown"]`, `["relative"]`, "", "", false},
		{"unsupported format", `{"full":{"delta":true},"range":true}`, `["keyword"]`, `["future"]`, "", "", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			params := fmt.Sprintf(`{"capabilities":{"general":{"positionEncodings":["utf-8"]},"textDocument":{"semanticTokens":{"requests":%s,"tokenTypes":%s,"tokenModifiers":["deprecated"],"formats":%s}}}}`, tt.requests, tt.types, tt.formats)
			replies := serveReferenceSessionWithParams(t, params,
				openReferenceDocument(uri, 1, "$value = \"disk\"\ncollect cloud:bucket $value {}"),
				semanticQuery("full", "full", uri),
				semanticRangeQuery("range", uri, 0, 0, 9, 0),
				semanticDeltaQuery("delta", uri, "unknown"),
			)
			capabilities := readSemanticCapabilities(t, replies["init"])
			if tt.full == "" {
				checkRPCError(t, replies["full"], `"full"`, -32601)
			}
			if tt.ranged == "" {
				checkRPCError(t, replies["range"], `"range"`, -32601)
			}
			if !tt.delta {
				checkRPCError(t, replies["delta"], `"delta"`, -32601)
			}
			if tt.full == "" && tt.ranged == "" {
				if capabilities.Tokens != nil {
					t.Fatalf("advertised unnegotiated semantic tokens: %+v", capabilities.Tokens)
				}
				return
			}
			provider := capabilities.Tokens
			if capabilities.PositionEncoding != "utf-16" || provider == nil || string(provider.Full) != tt.full || string(provider.Range) != tt.ranged {
				t.Fatalf("unexpected semantic token negotiation: %s", replies["init"].Result)
			}
			types, modifiers := provider.Legend.TokenTypes, provider.Legend.TokenModifiers
			if len(types) != 2 || !slices.Contains(types, "keyword") || !slices.Contains(types, "variable") ||
				modifiers == nil || len(modifiers) != 0 {
				t.Fatalf("legend must contain only mutually supported types and modifiers: %+v", provider.Legend)
			}
			want := []semanticWireToken{{0, 1, 5, "variable"}, {1, 0, 7, "keyword"}, {1, 22, 5, "variable"}}
			for _, request := range []struct {
				id      string
				enabled bool
			}{
				{"full", tt.full != ""},
				{"range", tt.ranged != ""},
				{"delta", tt.delta},
			} {
				if request.enabled {
					if got := readSemanticTokens(t, replies[request.id], provider.Legend); !slices.Equal(got, want) {
						t.Errorf("%s: got %v, want %v", request.id, got, want)
					}
				}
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

func TestServeSemanticTokensRange(t *testing.T) {
	const uri = "untitled:SemanticRange"
	const source = "\n$record = [\"é😀\", \"next\", \"line\r\n\nlast\"]"
	params := `{"capabilities":{"textDocument":{"semanticTokens":{"requests":{"full":true,"range":true},"tokenTypes":["string"],"tokenModifiers":[],"formats":["relative"]}}}}`
	replies := serveReferenceSessionWithParams(t, params,
		semanticRangeQuery("unopened", uri, 0, 0, 9, 0),
		openReferenceDocument(uri, 1, source),
		semanticRangeQuery("wide", uri, 1, 13, 1, 19),
		semanticRangeQuery("multiline", uri, 1, 20, 3, 2),
		semanticRangeQuery("gap", uri, 1, 16, 1, 18),
		semanticRangeQuery("empty", uri, 1, 20, 1, 20),
		semanticRangeQuery("backward", uri, 1, 20, 1, 19),
		semanticRangeQuery("negative", uri, -1, 0, 1, 0),
		semanticQuery("missing-range", "range", uri),
		semanticQuery("full", "full", uri),
	)
	legend := requestedSemanticLegend(t, replies["init"])
	tokens := []semanticWireToken{{1, 11, 5, "string"}, {1, 18, 6, "string"}, {1, 26, 5, "string"}, {3, 0, 5, "string"}}
	for _, tt := range []struct {
		id   string
		want []semanticWireToken
	}{
		{"unopened", nil}, {"wide", tokens[:2]}, {"multiline", tokens[1:]},
		{"gap", nil}, {"empty", nil}, {"full", tokens},
	} {
		if got := readSemanticTokens(t, replies[tt.id], legend); !slices.Equal(got, tt.want) {
			t.Errorf("%s: got %v, want %v", tt.id, got, tt.want)
		}
	}
	for _, id := range []string{"backward", "negative", "missing-range"} {
		checkRPCError(t, replies[id], fmt.Sprintf("%q", id), -32602)
	}
}

func TestServeSemanticTokensDelta(t *testing.T) {
	const uri, other = "untitled:Delta", "untitled:Other"
	const source = "$value = \"first\"\n$other = \"keep\"\n$last = \"rest\""
	const params = `{"capabilities":{"textDocument":{"semanticTokens":{"requests":{"full":{"delta":true},"range":true},"tokenTypes":["string"],"tokenModifiers":[],"formats":["relative"]}}}}`
	var out bytes.Buffer
	s := server{out: &out, documents: make(map[string]openDocument)}
	call := func(body string) testReply {
		t.Helper()
		if _, err := s.handle(t.Context(), []byte(body)); err != nil {
			t.Fatal(err)
		}
		for _, reply := range testReplies(t, &out) {
			if len(reply.ID) != 0 {
				return reply
			}
		}
		return testReply{}
	}
	call(`{"jsonrpc":"2.0","id":"init","method":"initialize","params":` + params + `}`)
	call(openReferenceDocument(uri, 1, source))
	checkRPCError(t, call(semanticQuery("missing-id", "full/delta", uri)), `"missing-id"`, -32602)
	base := readSemanticFullResult(t, call(semanticQuery("base", "full", uri)))
	if base.ResultID == "" || len(base.Data) == 0 {
		t.Fatalf("missing ID or tokens in full response: %+v", base)
	}

	call(changeReferenceDocument(uri, 2, "\n"+source))
	shifted := readSemanticDelta(t, call(semanticDeltaQuery("shifted", uri, base.ResultID)))
	if shifted.ResultID == base.ResultID || len(shifted.Edits) != 1 ||
		shifted.Edits[0].Start != 0 || shifted.Edits[0].DeleteCount != 1 ||
		!slices.Equal(shifted.Edits[0].Data, []uint32{1}) {
		t.Fatalf("moving all tokens one line should change only the first integer: %+v", shifted)
	}
	visible := readSemanticFullResult(t, call(semanticRangeQuery("visible", uri, 1, 0, 2, 0)))
	if visible.ResultID != "" || len(visible.Data) != 5 {
		t.Fatalf("range reply must not replace the full-document snapshot: %+v", visible)
	}

	call(changeReferenceDocument(uri, 3, "\n"+strings.Replace(source, "first", "FIRST", 1)))
	unchanged := readSemanticDelta(t, call(semanticDeltaQuery("unchanged", uri, shifted.ResultID)))
	if unchanged.ResultID != shifted.ResultID || len(unchanged.Edits) != 0 {
		t.Fatalf("same encoding should keep its ID with no edits: %+v", unchanged)
	}
	expired := readSemanticFullResult(t, call(semanticDeltaQuery("expired", uri, base.ResultID)))
	wantShifted := slices.Clone(base.Data)
	wantShifted[0] = 1
	if expired.ResultID != shifted.ResultID || !slices.Equal(expired.Data, wantShifted) {
		t.Fatalf("expired ID must receive the current full result: %+v", expired)
	}

	call(changeReferenceDocument(uri, 4, "\n\n"+source))
	call(changeReferenceDocument(uri, 5, ""))
	cleared := readSemanticDelta(t, call(semanticDeltaQuery("cleared", uri, shifted.ResultID)))
	if cleared.ResultID == shifted.ResultID || len(cleared.Edits) != 1 ||
		cleared.Edits[0].Start != 0 || cleared.Edits[0].DeleteCount != len(base.Data) || len(cleared.Edits[0].Data) != 0 {
		t.Fatalf("clearing all tokens after two unsent changes: %+v", cleared)
	}

	call(changeReferenceDocument(uri, 6, source))
	restored := readSemanticDelta(t, call(semanticDeltaQuery("restored", uri, cleared.ResultID)))
	if restored.ResultID == cleared.ResultID || len(restored.Edits) != 1 ||
		restored.Edits[0].Start != 0 || restored.Edits[0].DeleteCount != 0 || !slices.Equal(restored.Edits[0].Data, base.Data) {
		t.Fatalf("restoring tokens from an empty result: %+v", restored)
	}

	call(openReferenceDocument(other, 1, source))
	alien := readSemanticFullResult(t, call(semanticDeltaQuery("other", other, restored.ResultID)))
	if alien.ResultID == "" || alien.ResultID == restored.ResultID || !slices.Equal(alien.Data, base.Data) {
		t.Fatalf("another document's ID must not be a delta base: %+v", alien)
	}

	call(fmt.Sprintf(`{"jsonrpc":"2.0","method":"textDocument/didClose","params":{"textDocument":{"uri":%q}}}`, uri))
	closed := readSemanticFullResult(t, call(semanticDeltaQuery("closed", uri, restored.ResultID)))
	if closed.ResultID != "" || len(closed.Data) != 0 {
		t.Fatalf("closed documents must not retain results: %+v", closed)
	}
	call(openReferenceDocument(uri, 1, source))
	reopened := readSemanticFullResult(t, call(semanticDeltaQuery("reopened", uri, restored.ResultID)))
	if reopened.ResultID == "" || reopened.ResultID == restored.ResultID || !slices.Equal(reopened.Data, base.Data) {
		t.Fatalf("reopened document must return new full data: %+v", reopened)
	}
}

func semanticInitParams(types string) string {
	return fmt.Sprintf(`{"capabilities":{"textDocument":{"semanticTokens":{"requests":{"full":true},"tokenTypes":%s,"tokenModifiers":["definition","declaration"],"formats":["relative"]}}}}`, types)
}

func semanticQuery(id, kind, uri string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":%q,"method":"textDocument/semanticTokens/%s","params":{"textDocument":{"uri":%q}}}`, id, kind, uri)
}

func semanticRangeQuery(id, uri string, startLine, startCharacter, endLine, endCharacter int) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":%q,"method":"textDocument/semanticTokens/range","params":{"textDocument":{"uri":%q},"range":{"start":{"line":%d,"character":%d},"end":{"line":%d,"character":%d}}}}`, id, uri, startLine, startCharacter, endLine, endCharacter)
}

func semanticDeltaQuery(id, uri, previousID string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":%q,"method":"textDocument/semanticTokens/full/delta","params":{"textDocument":{"uri":%q},"previousResultId":%q}}`, id, uri, previousID)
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

func readSemanticFullResult(t *testing.T, reply testReply) semanticTokenResult {
	t.Helper()
	var result semanticTokenResult
	if err := json.Unmarshal(reply.Result, &result); reply.Error != nil || err != nil || result.Data == nil || len(result.Data)%5 != 0 {
		t.Fatalf("unexpected semantic token response %s (RPC error: %+v, decode error: %v)", reply.Result, reply.Error, err)
	}
	return result
}

func readSemanticDelta(t *testing.T, reply testReply) semanticTokenDelta {
	t.Helper()
	var result semanticTokenDelta
	if err := json.Unmarshal(reply.Result, &result); reply.Error != nil || err != nil || result.ResultID == "" || result.Edits == nil {
		t.Fatalf("unexpected semantic token delta %s (RPC error: %+v, decode error: %v)", reply.Result, reply.Error, err)
	}
	return result
}

func readSemanticTokens(t *testing.T, reply testReply, legend semanticTokensLegend) []semanticWireToken {
	t.Helper()
	result := readSemanticFullResult(t, reply)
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
