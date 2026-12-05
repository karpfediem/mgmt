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

// Package lsp serves MCL editor requests using the compiler and open documents.
package lsp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"runtime/debug"
	"unicode/utf8"

	"github.com/purpleidea/mgmt/lang/parser"
)

const (
	jsonRPCVersion     = "2.0"
	codeParseError     = -32700
	codeInvalidRequest = -32600
	codeMethodNotFound = -32601
	codeInvalidParams  = -32602
	codeRequestFailed  = -32803
	codeNotInitialized = -32002
)

type message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  *string         `json:"method"`
	Params  json.RawMessage `json:"params"`
	Result  json.RawMessage `json:"result"`
	Error   json.RawMessage `json:"error"`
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
	Save      bool `json:"save"`
}

type textEdit struct {
	Range   sourceRange `json:"range"`
	NewText string      `json:"newText"`
}

type completionOptions struct {
	TriggerCharacters []string `json:"triggerCharacters"`
}

type renameOptions struct {
	PrepareProvider bool `json:"prepareProvider"`
}

type capabilities struct {
	PositionEncoding          string                 `json:"positionEncoding"`
	TextDocumentSync          syncOptions            `json:"textDocumentSync"`
	DefinitionProvider        bool                   `json:"definitionProvider"`
	HoverProvider             bool                   `json:"hoverProvider"`
	ReferencesProvider        bool                   `json:"referencesProvider"`
	DocumentSymbolProvider    bool                   `json:"documentSymbolProvider"`
	DocumentHighlightProvider bool                   `json:"documentHighlightProvider"`
	SemanticTokensProvider    *semanticTokensOptions `json:"semanticTokensProvider,omitempty"`
	CompletionProvider        completionOptions      `json:"completionProvider"`
	DocumentFormatting        bool                   `json:"documentFormattingProvider"`
	RenameProvider            renameOptions          `json:"renameProvider"`
}

type serverInfo struct {
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
}

type initializeParams struct {
	WorkspaceFolders []struct {
		URI string `json:"uri"`
	} `json:"workspaceFolders"`
	RootURI               string          `json:"rootUri"`
	InitializationOptions json.RawMessage `json:"initializationOptions"`
	Capabilities          struct {
		Workspace struct {
			WorkspaceEdit struct {
				DocumentChanges bool `json:"documentChanges"`
			} `json:"workspaceEdit"`
			DidChangeWatchedFiles struct {
				DynamicRegistration    bool `json:"dynamicRegistration"`
				RelativePatternSupport bool `json:"relativePatternSupport"`
			} `json:"didChangeWatchedFiles"`
		} `json:"workspace"`
		TextDocument struct {
			DocumentSymbol struct {
				HierarchicalDocumentSymbolSupport bool `json:"hierarchicalDocumentSymbolSupport"`
			} `json:"documentSymbol"`
			Hover struct {
				ContentFormat []string `json:"contentFormat"`
			} `json:"hover"`
			Completion struct {
				CompletionItem struct {
					DocumentationFormat []string `json:"documentationFormat"`
				} `json:"completionItem"`
			} `json:"completion"`
			SemanticTokens     *semanticTokensClientCapabilities `json:"semanticTokens"`
			PublishDiagnostics struct {
				RelatedInformation bool `json:"relatedInformation"`
			} `json:"publishDiagnostics"`
		} `json:"textDocument"`
	} `json:"capabilities"`
}

type document struct {
	URI     string  `json:"uri"`
	Version *int32  `json:"version"`
	Text    *string `json:"text"`
}

type openDocument struct {
	path        string
	text        string
	version     int32
	syntax      []diagnostic
	diagnostics diagnosticCheck
	published   []diagnostic
	semantic    semanticTokenDocument
	metaFields  []parser.ResourceMetaSpan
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
	out                                        io.Writer
	logf                                       func(string, ...interface{})
	version                                    string
	state                                      sessionState
	documents                                  map[string]openDocument
	references                                 *referenceSnapshot
	roots                                      []string
	moduleRoots                                []string
	workspace                                  workspaceIndex
	diagnosticInputs                           workspaceIndex
	diagnosticRelated                          bool
	watchWorkspaceFiles                        bool
	moduleRootWatches                          moduleRootWatches
	semanticTokens                             *semanticTokensOptions
	semanticTokenSequence                      uint64
	hierarchicalDocumentSymbols                bool
	hoverFormat, completionDocumentationFormat string
	renameDocumentChanges                      bool
}

// Serve runs a single LSP session on in and out. It writes only framed JSON-RPC
// messages to out, and returns nil on end of input or exit after shutdown. The
// caller retains ownership of both streams. Cancellation is checked between
// messages; the caller must unblock any pending I/O to interrupt it promptly.
// When logf is non-nil, it receives debug events, never protocol payloads.
func Serve(ctx context.Context, version string, in io.Reader, out io.Writer, logf func(string, ...interface{})) error {
	if version == "" {
		version = buildVersion()
	}
	s := server{out: out, logf: logf, version: version, documents: make(map[string]openDocument)}
	if logf != nil {
		logf("lsp: session started")
		defer logf("lsp: session stopped")
	}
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
	if msg.JSONRPC != jsonRPCVersion || !validID(msg.ID) {
		return false, s.fail(nil, codeInvalidRequest, "Invalid Request")
	}
	if msg.Method == nil {
		if len(msg.ID) != 0 && (len(msg.Result) != 0) != (len(msg.Error) != 0) {
			// Client responses (including to watcher registration) do not
			// require a further response from the server.
			return false, nil
		}
		return false, s.fail(nil, codeInvalidRequest, "Invalid Request")
	}
	if len(msg.ID) != 0 {
		return false, s.request(ctx, *msg.Method, msg.ID, msg.Params)
	}
	if *msg.Method == "exit" {
		s.logMethod("notification", "exit")
		if s.state != shutDown {
			return true, errors.New("LSP client exited without shutdown")
		}
		return true, nil
	}
	if s.state != initialized {
		return false, nil
	}
	return false, s.notify(ctx, *msg.Method, msg.Params)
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

// Log only after dispatch recognizes a method. Unknown methods and string
// request IDs are arbitrary client text, just like document contents.
func (s *server) logMethod(kind, method string) {
	if s.logf != nil {
		s.logf("lsp: %s %s", kind, method)
	}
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
		s.logMethod("request", method)
		if s.state != starting {
			return s.fail(id, codeInvalidRequest, "Server already initialized")
		}
		if len(params) == 0 || params[0] != '{' {
			return s.fail(id, codeInvalidParams, "Invalid params")
		}
		var p initializeParams
		if err := json.Unmarshal(params, &p); err != nil {
			return s.fail(id, codeInvalidParams, "Invalid params")
		}
		s.semanticTokens = negotiateSemanticTokens(p.Capabilities.TextDocument.SemanticTokens)
		s.hierarchicalDocumentSymbols = p.Capabilities.TextDocument.DocumentSymbol.HierarchicalDocumentSymbolSupport
		s.hoverFormat = preferredDocumentationFormat(p.Capabilities.TextDocument.Hover.ContentFormat)
		s.completionDocumentationFormat = preferredDocumentationFormat(p.Capabilities.TextDocument.Completion.CompletionItem.DocumentationFormat)
		s.renameDocumentChanges = p.Capabilities.Workspace.WorkspaceEdit.DocumentChanges
		s.diagnosticRelated = p.Capabilities.TextDocument.PublishDiagnostics.RelatedInformation
		s.watchWorkspaceFiles = p.Capabilities.Workspace.DidChangeWatchedFiles.DynamicRegistration
		s.moduleRootWatches.enabled = s.watchWorkspaceFiles && p.Capabilities.Workspace.DidChangeWatchedFiles.RelativePatternSupport
		result := struct {
			Capabilities capabilities `json:"capabilities"`
			ServerInfo   serverInfo   `json:"serverInfo"`
		}{
			Capabilities: capabilities{
				// LSP requires clients to support UTF-16, even when it is
				// not listed in general.positionEncodings.
				PositionEncoding:          "utf-16",
				TextDocumentSync:          syncOptions{OpenClose: true, Change: 1, Save: true}, // Full sync.
				DefinitionProvider:        true,
				HoverProvider:             true,
				ReferencesProvider:        true,
				DocumentSymbolProvider:    true,
				DocumentHighlightProvider: true,
				SemanticTokensProvider:    s.semanticTokens,
				CompletionProvider:        completionOptions{TriggerCharacters: []string{"$", ".", ":", `"`}},
				DocumentFormatting:        true,
				RenameProvider:            renameOptions{PrepareProvider: true},
			},
			ServerInfo: serverInfo{Name: "mgmt", Version: s.version},
		}
		s.roots = p.workspaceRoots()
		s.moduleRoots = configuredModuleRoots(s.roots, parseWorkspaceModuleRoots(p.InitializationOptions))
		s.state = initialized
		return writeFrame(s.out, response{JSONRPC: jsonRPCVersion, ID: id, Result: result})

	case "shutdown":
		s.logMethod("request", method)
		if len(params) != 0 && string(params) != "null" {
			return s.fail(id, codeInvalidParams, "Invalid params")
		}
		s.state = shutDown
		return writeFrame(s.out, response{JSONRPC: jsonRPCVersion, ID: id, Result: json.RawMessage("null")})

	case "textDocument/definition", "textDocument/hover", "textDocument/references":
		s.logMethod("request", method)
		return s.referenceRequest(ctx, method, id, params)

	case "textDocument/documentSymbol":
		s.logMethod("request", method)
		return s.documentSymbolRequest(ctx, id, params)

	case "textDocument/documentHighlight":
		s.logMethod("request", method)
		return s.documentHighlightRequest(ctx, id, params)

	case "textDocument/semanticTokens/full", "textDocument/semanticTokens/range", "textDocument/semanticTokens/full/delta":
		s.logMethod("request", method)
		return s.semanticTokensRequest(method, id, params)

	case "textDocument/completion":
		s.logMethod("request", method)
		return s.completionRequest(ctx, id, params)

	case "textDocument/formatting":
		s.logMethod("request", method)
		return s.formattingRequest(ctx, id, params)

	case "textDocument/prepareRename", "textDocument/rename":
		s.logMethod("request", method)
		return s.renameRequest(ctx, method, id, params)

	default:
		return s.fail(id, codeMethodNotFound, "Method not found")
	}
}

func buildVersion() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	if info.Main.Version != "" && info.Main.Version != "(devel)" {
		return info.Main.Version
	}
	var revision string
	var modified bool
	for _, setting := range info.Settings {
		switch setting.Key {
		case "vcs.revision":
			revision = setting.Value
		case "vcs.modified":
			modified = setting.Value == "true"
		}
	}
	if revision != "" && modified {
		revision += "+dirty"
	}
	return revision
}

func (p initializeParams) workspaceRoots() []string {
	var roots []string
	seen := make(map[string]bool)
	for _, folder := range p.WorkspaceFolders {
		if root := localFilePath(folder.URI); root != "" {
			root = filepath.Clean(root)
			if !seen[root] {
				seen[root] = true
				roots = append(roots, root)
			}
		}
	}
	if len(roots) == 0 {
		if root := localFilePath(p.RootURI); root != "" {
			roots = append(roots, filepath.Clean(root))
		}
	}
	return roots
}

func (s *server) fail(id json.RawMessage, code int, message string) error {
	if s.logf != nil {
		s.logf("lsp: protocol error %d", code)
	}
	return writeFrame(s.out, response{
		JSONRPC: jsonRPCVersion,
		ID:      id,
		Error:   &responseError{Code: code, Message: message},
	})
}

func (s *server) notify(ctx context.Context, method string, params json.RawMessage) error {
	switch method {
	case "initialized":
		s.logMethod("notification", method)
		return s.initializeWatchers()

	case "workspace/didChangeConfiguration":
		s.logMethod("notification", method)
		return s.changeWorkspaceConfiguration(ctx, params)

	case "textDocument/didOpen":
		s.logMethod("notification", method)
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
		return s.updateDocument(ctx, doc.URI, openDocument{path: inputPath(doc.URI), text: *doc.Text, version: *doc.Version})

	case "textDocument/didChange":
		s.logMethod("notification", method)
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
		prev.text, prev.version = *p.ContentChanges[len(p.ContentChanges)-1].Text, *doc.Version
		return s.updateDocument(ctx, doc.URI, prev)

	case "textDocument/didClose":
		s.logMethod("notification", method)
		var p struct {
			TextDocument document `json:"textDocument"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return nil
		}
		uri := p.TextDocument.URI
		doc, open := s.documents[uri]
		if !open {
			return nil
		}
		delete(s.documents, uri)
		s.references = nil
		if err := s.publish(uri, nil, nil); err != nil {
			return err
		}
		if doc.path == "" {
			return nil
		}
		return s.refreshDiagnostics(ctx, "", map[string]struct{}{doc.path: {}})

	case "textDocument/didSave":
		s.logMethod("notification", method)
		var p struct {
			TextDocument document `json:"textDocument"`
		}
		if json.Unmarshal(params, &p) != nil {
			return nil
		}
		if path := inputPath(p.TextDocument.URI); path != "" {
			return s.refreshDiagnostics(ctx, "", map[string]struct{}{path: {}})
		}
		return nil

	case "workspace/didChangeWatchedFiles":
		s.logMethod("notification", method)
		var p struct {
			Changes []struct {
				URI string `json:"uri"`
			} `json:"changes"`
		}
		if json.Unmarshal(params, &p) != nil {
			return nil
		}
		paths := make(map[string]struct{}, len(p.Changes))
		for _, change := range p.Changes {
			if path := inputPath(change.URI); path != "" {
				paths[path] = struct{}{}
			}
		}
		if len(paths) == 0 {
			return nil
		}
		return s.refreshDiagnostics(ctx, "", paths)

	default:
		return nil // Unknown notifications have no response.
	}
}

func (s *server) updateDocument(ctx context.Context, uri string, doc openDocument) error {
	if prev, open := s.documents[uri]; open && prev.text == doc.text {
		prev.version = doc.version
		s.documents[uri] = prev
		return s.publish(uri, &prev.version, prev.published)
	}
	var tokens []parser.TokenSpan
	doc.syntax, tokens, doc.metaFields = analyzeInput(doc.path, doc.text, s.semanticTokens != nil)
	if s.semanticTokens != nil {
		doc.semantic.update(s.semanticTokens.encode(doc.text, tokens))
	}
	if doc.path == "" {
		doc.published = doc.syntax
	}
	s.documents[uri] = doc
	s.references = nil
	if doc.path == "" {
		return s.publish(uri, &doc.version, doc.syntax)
	}
	return s.refreshDiagnostics(ctx, uri, map[string]struct{}{doc.path: {}})
}

func (s *server) publish(uri string, version *int32, diagnostics []diagnostic) error {
	if s.out == nil {
		return nil // One-shot validation reads the diagnostics without sending a notification.
	}
	if s.logf != nil {
		s.logf("lsp: publishing %d diagnostics", len(diagnostics))
	}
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
