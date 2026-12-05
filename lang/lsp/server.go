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

// Package lsp serves editor diagnostics and variable references for MCL.
package lsp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

const (
	jsonRPCVersion     = "2.0"
	codeParseError     = -32700
	codeInvalidRequest = -32600
	codeMethodNotFound = -32601
	codeInvalidParams  = -32602
	codeNotInitialized = -32002
)

type message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  *string         `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *responseError  `json:"error,omitempty"`
}

type responseError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type syncOptions struct {
	OpenClose bool `json:"openClose"`
	Change    int  `json:"change"`
}

type capabilities struct {
	PositionEncoding   string      `json:"positionEncoding"`
	TextDocumentSync   syncOptions `json:"textDocumentSync"`
	DefinitionProvider bool        `json:"definitionProvider"`
	HoverProvider      bool        `json:"hoverProvider"`
	ReferencesProvider bool        `json:"referencesProvider"`
}

type document struct {
	URI     string  `json:"uri"`
	Version *int32  `json:"version"`
	Text    *string `json:"text"`
}

type openDocument struct {
	path    string
	text    string
	version int32
}

type documentChange struct {
	Text  *string         `json:"text"`
	Range json.RawMessage `json:"range"`
}

type sessionState uint8

const (
	starting sessionState = iota
	initialized
	shutDown
)

type server struct {
	out        io.Writer
	state      sessionState
	documents  map[string]openDocument
	references *referenceSnapshot
	project    *referenceProject
}

// Serve runs a single LSP session on in and out. It writes only framed JSON-RPC
// messages to out, and returns nil on end of input or exit after shutdown. The
// caller retains ownership of both streams. Cancellation is checked between
// messages; the caller must unblock any pending I/O to interrupt it promptly.
func Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	s := server{out: out, documents: make(map[string]openDocument)}
	reader := bufio.NewReaderSize(in, maxHeaderBytes)
	for ctx.Err() == nil {
		body, err := readFrame(reader)
		if ctx.Err() != nil {
			break
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		exit, err := s.handle(ctx, body)
		if exit || err != nil {
			return err
		}
	}
	return ctx.Err()
}

func (s *server) handle(ctx context.Context, body []byte) (bool, error) {
	if !utf8.Valid(body) {
		return false, s.fail(nil, codeParseError, "Parse error")
	}
	var msg message
	if err := json.Unmarshal(body, &msg); err != nil {
		var syntax *json.SyntaxError
		if errors.As(err, &syntax) {
			return false, s.fail(nil, codeParseError, "Parse error")
		}
		return false, s.fail(nil, codeInvalidRequest, "Invalid Request")
	}
	if msg.JSONRPC != jsonRPCVersion || msg.Method == nil || !validID(msg.ID) {
		return false, s.fail(nil, codeInvalidRequest, "Invalid Request")
	}
	if len(msg.ID) != 0 {
		return false, s.request(ctx, *msg.Method, msg.ID, msg.Params)
	}
	if *msg.Method == "exit" {
		if s.state != shutDown {
			return true, errors.New("LSP client exited without shutdown")
		}
		return true, nil
	}
	if s.state != initialized {
		return false, nil
	}
	return false, s.notify(*msg.Method, msg.Params)
}

// IDs are already validated JSON values. Keep their original representation
// rather than decoding numbers through float64 or changing strings to numbers.
func validID(id json.RawMessage) bool {
	if len(id) == 0 { // notification
		return true
	}
	b := id[0]
	return b == 'n' || b == '"' || b == '-' || b >= '0' && b <= '9'
}

func (s *server) request(ctx context.Context, method string, id, params json.RawMessage) error {
	if s.state == shutDown {
		return s.fail(id, codeInvalidRequest, "Server has shut down")
	}
	if s.state == starting && method != "initialize" {
		return s.fail(id, codeNotInitialized, "Server not initialized")
	}
	switch method {
	case "initialize":
		if s.state != starting {
			return s.fail(id, codeInvalidRequest, "Server already initialized")
		}
		if len(params) == 0 || params[0] != '{' {
			return s.fail(id, codeInvalidParams, "Invalid params")
		}
		project, err := parseReferenceProject(params)
		if err != nil {
			return s.fail(id, codeInvalidParams, err.Error())
		}
		result := struct {
			Capabilities capabilities `json:"capabilities"`
		}{
			Capabilities: capabilities{
				PositionEncoding:   "utf-16",
				TextDocumentSync:   syncOptions{OpenClose: true, Change: 1}, // Full sync.
				DefinitionProvider: true,
				HoverProvider:      true,
				ReferencesProvider: true,
			},
		}
		s.project = project
		s.state = initialized
		return writeFrame(s.out, response{JSONRPC: jsonRPCVersion, ID: id, Result: result})

	case "shutdown":
		if len(params) != 0 && string(params) != "null" {
			return s.fail(id, codeInvalidParams, "Invalid params")
		}
		s.state = shutDown
		return writeFrame(s.out, response{JSONRPC: jsonRPCVersion, ID: id, Result: json.RawMessage("null")})

	case "textDocument/definition", "textDocument/hover", "textDocument/references":
		return s.referenceRequest(ctx, method, id, params)

	default:
		return s.fail(id, codeMethodNotFound, "Method not found")
	}
}

func parseReferenceProject(params json.RawMessage) (*referenceProject, error) {
	var p struct {
		RootURI json.RawMessage `json:"rootUri"`
		Options json.RawMessage `json:"initializationOptions"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, errors.New("Invalid params")
	}
	// The LSP permits arbitrary initialization options. Only an object
	// containing our explicit entrypoint option opts in.
	if len(p.Options) == 0 || p.Options[0] != '{' {
		return nil, nil
	}
	var options map[string]json.RawMessage
	if err := json.Unmarshal(p.Options, &options); err != nil {
		return nil, errors.New("Invalid initializationOptions")
	}
	rawEntry, ok := options["entrypoint"]
	if !ok {
		return nil, nil
	}
	var entry string
	if err := json.Unmarshal(rawEntry, &entry); err != nil ||
		!filepath.IsLocal(entry) || filepath.Clean(entry) != entry ||
		filepath.Ext(entry) != ".mcl" || strings.ContainsAny(entry, "\x00\\") {
		return nil, errors.New("entrypoint must be a clean root-relative .mcl path")
	}
	var rootURI string
	if err := json.Unmarshal(p.RootURI, &rootURI); err != nil {
		return nil, errors.New("rootUri must be a local file URI when entrypoint is set")
	}
	root := localFilePath(rootURI)
	if root == "" {
		return nil, errors.New("rootUri must be a local file URI when entrypoint is set")
	}
	root = filepath.Clean(root)
	return &referenceProject{root: root, entry: filepath.Join(root, entry)}, nil
}

func (s *server) fail(id json.RawMessage, code int, message string) error {
	return writeFrame(s.out, response{
		JSONRPC: jsonRPCVersion,
		ID:      id,
		Error:   &responseError{Code: code, Message: message},
	})
}

func (s *server) notify(method string, params json.RawMessage) error {
	switch method {
	case "textDocument/didOpen":
		var p struct {
			TextDocument document `json:"textDocument"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return nil
		}
		doc := p.TextDocument
		if doc.URI == "" || doc.Version == nil || doc.Text == nil {
			return nil
		}
		if prev, open := s.documents[doc.URI]; open && *doc.Version <= prev.version {
			return nil
		}
		s.documents[doc.URI] = openDocument{path: documentPath(doc.URI), text: *doc.Text, version: *doc.Version}
		s.references = nil
		return s.publish(doc.URI, doc.Version, syntaxDiagnostics(*doc.Text))

	case "textDocument/didChange":
		var p struct {
			TextDocument   document         `json:"textDocument"`
			ContentChanges []documentChange `json:"contentChanges"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return nil
		}
		doc := p.TextDocument
		prev, open := s.documents[doc.URI]
		if !open || doc.Version == nil || *doc.Version <= prev.version || len(p.ContentChanges) == 0 {
			return nil
		}
		for _, change := range p.ContentChanges {
			if len(change.Range) != 0 || change.Text == nil {
				return nil // An incremental edit is not a full document snapshot.
			}
		}
		text := *p.ContentChanges[len(p.ContentChanges)-1].Text
		prev.text, prev.version = text, *doc.Version
		s.documents[doc.URI] = prev
		s.references = nil
		return s.publish(doc.URI, doc.Version, syntaxDiagnostics(text))

	case "textDocument/didClose":
		var p struct {
			TextDocument document `json:"textDocument"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return nil
		}
		uri := p.TextDocument.URI
		if _, open := s.documents[uri]; !open {
			return nil
		}
		delete(s.documents, uri)
		s.references = nil
		return s.publish(uri, nil, nil)

	default:
		return nil // Unknown notifications have no response.
	}
}

func (s *server) publish(uri string, version *int32, diagnostics []diagnostic) error {
	if diagnostics == nil {
		diagnostics = []diagnostic{} // LSP requires an array, even when clearing.
	}
	return writeFrame(s.out, struct {
		JSONRPC string             `json:"jsonrpc"`
		Method  string             `json:"method"`
		Params  publishDiagnostics `json:"params"`
	}{
		JSONRPC: jsonRPCVersion,
		Method:  "textDocument/publishDiagnostics",
		Params: publishDiagnostics{
			URI:         uri,
			Version:     version,
			Diagnostics: diagnostics,
		},
	})
}

type publishDiagnostics struct {
	URI         string       `json:"uri"`
	Version     *int32       `json:"version,omitempty"`
	Diagnostics []diagnostic `json:"diagnostics"`
}
