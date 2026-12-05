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

package parser

import (
	"io"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/purpleidea/mgmt/lang/ast"
	"github.com/purpleidea/mgmt/lang/interfaces"
	langUtil "github.com/purpleidea/mgmt/lang/util"
)

// CompletionContext describes an editor slot in the native grammar. Start
// and End are the bytes to replace; qualifiers and sigils that are already
// present are outside that range. Scopes are ordered innermost first.
type CompletionContext struct {
	Start, End      int
	Prefix          string
	Words           []string
	Qualifier       string
	Variables       bool
	HasDollar       bool
	Functions       bool
	Classes         bool
	Import          bool
	ImportQuoted    bool
	ImportUnclosed  bool
	ResourceKind    bool
	CapitalizedKind bool
	FieldKind       string
	MetaProperty    bool
	FieldDelimiter  string // existing colon or rocket after the key being replaced
	UsedFields      map[string]bool
	Scopes          []CompletionScope
}

// CompletionScope holds written declarations, including declarations whose
// bodies have not been scoped or type checked yet.
type CompletionScope struct {
	Program *ast.StmtProg
	Args    []*interfaces.Arg
}

type completionCapture struct {
	offset      int
	stack, tail []yySymType
	anchor      int // index of first token excluded from the prefix
	start, end  int
	quoted      bool
	unclosed    bool
}

// CompletionAt uses the compiler's lexer and yacc states, including editor
// statement recovery. The lookahead is captured before consuming the token
// being edited, so incomplete identifiers do not change the expected grammar.
func CompletionAt(source string, offset int) CompletionContext {
	if offset < 0 || offset > len(source) {
		return CompletionContext{}
	}
	capture := &completionCapture{offset: offset, start: offset, end: offset}
	lp := &lexParseAST{tokens: &tokenCollector{source: source}, completion: capture}
	var input io.Reader = strings.NewReader(source)
	if !strings.HasSuffix(source, "\n") {
		input = io.MultiReader(input, strings.NewReader("\n"))
	}
	_ = runLexParse(input, lp)
	for _, token := range lp.tokens.spans {
		if token.Start >= offset {
			break
		}
		if token.terminal == COMMENT && offset <= token.End {
			return CompletionContext{}
		}
	}
	c := CompletionContext{Start: capture.start, End: capture.end, Prefix: source[capture.start:offset]}
	stack := completionStack(capture.stack)
	if len(stack) == 0 {
		return c
	}
	before := lp.tokens.spans[:capture.anchor]
	if capture.quoted {
		c.Import = lastTerminal(before) == IMPORT_IDENTIFIER && stack.accepts(STRING)
		c.ImportQuoted = c.Import
		c.ImportUnclosed = c.Import && capture.unclosed
		return c
	}
	if lastTerminal(before) == IMPORT_IDENTIFIER && stack.accepts(STRING) {
		c.Import = true
		return c
	}

	if c.resourceFields(source, stack, lp.ast, lp.tokens.spans[capture.anchor:]) {
		return c
	}

	c.Qualifier, before = completionQualifier(source, before, DOT)
	c.HasDollar = lastTerminal(before) == DOLLAR
	if !c.HasDollar {
		c.Classes = lastTerminal(before) == INCLUDE_IDENTIFIER && stack.accepts(IDENTIFIER)
		// Calls accept qualified identifiers; a declaration with the same
		// "identifier ( ... )" token shape does not.
		c.Functions = !c.Classes && stack.accepts(IDENTIFIER, DOT, IDENTIFIER, OPEN_PAREN, CLOSE_PAREN)
	}
	if c.HasDollar {
		if c.Qualifier == "" {
			c.Variables = stack.accepts(IDENTIFIER, DOT, IDENTIFIER)
		} else {
			c.Variables = stack.accepts(IDENTIFIER)
		}
	} else if c.Qualifier == "" {
		c.Variables = stack.accepts(DOLLAR, IDENTIFIER, DOT, IDENTIFIER)
		for _, word := range completionWords {
			if stack.accepts(word.terminal) {
				c.Words = append(c.Words, word.text)
			}
		}
		if lastTerminal(before) == AS_IDENTIFIER && stack.accepts(MULTIPLY) {
			c.Words = append(c.Words, interfaces.BareSymbol)
		}
		if c.ResourceKind = stack.accepts(IDENTIFIER, STRING, OPEN_CURLY); c.ResourceKind {
			c.Qualifier, _ = completionQualifier(source, before, COLON)
		}
		if stack.accepts(CAPITALIZED_IDENTIFIER, OPEN_BRACK) &&
			(!c.ResourceKind || c.Prefix != "" && c.Prefix[0] >= 'A' && c.Prefix[0] <= 'Z') {
			c.ResourceKind, c.CapitalizedKind = true, true
			c.Qualifier, _ = completionQualifier(source, before, COLON)
		}
	}

	if c.Variables || c.Functions || c.Classes {
		c.Scopes = completionScopes(lp.ast, stack, capture.tail, completionPointAt(source, c.Start))
	}
	return c
}

func (c *CompletionContext) resourceFields(source string, stack completionStack, program interfaces.Stmt, after []TokenSpan) bool {
	// A Meta member has the same IDENTIFIER ROCKET suffix as an ordinary
	// resource field. Check the already shifted namespace and colon as well.
	top := len(stack) - 1
	var namespace yySymType
	member := stack.at(top, COLON) && stack.at(top-1, CAPITALIZED_IDENTIFIER)
	if member {
		namespace = stack[top-1]
		stack = stack[:top-1]
	}
	if !stack.accepts(CAPITALIZED_IDENTIFIER, COLON, IDENTIFIER, ROCKET) {
		return false
	}
	kind, name, fields := stack.resource()
	if name == nil {
		return true
	}
	point := completionPointAt(source, c.Start)
	if member {
		if namespace.str != ast.MetaField {
			return true // the parser rejects other namespaces in this slot
		}
		c.MetaProperty = true
		point = completionPoint{namespace.row, namespace.col}
	} else {
		for _, token := range after {
			if token.Start < c.End {
				continue
			}
			if token.terminal == COLON || token.terminal == ROCKET {
				c.FieldDelimiter = source[token.Start:token.End]
			}
			break
		}
	}

	c.FieldKind = kind
	c.UsedFields = make(map[string]bool)
	c.addUsedFields(fields, point)
	if program != nil {
		_ = program.Apply(func(node interfaces.Node) error {
			if res, ok := node.(*ast.StmtRes); ok && res.Name == name {
				c.addUsedFields(res.Contents, point)
			}
			return nil
		})
	}
	return true
}

// This is the only hook in the generated parser. Lexing and all reductions,
// including syntax-error recovery, still run as usual.
func completionLookahead(lex yyLexer, value *yySymType, stack []yySymType) (int, int) {
	lp := cast(lex)
	if lp.completion == nil {
		return yylex1(lex, value)
	}
	previous := len(lp.tokens.spans)
	char, terminal := yylex1(lex, value)
	err, _ := lp.lexerErr.(*LexParseErr)
	invalidIdentifier := char == ERROR && err != nil && err.Err == ErrLexerInvalidIdentifier
	lp.completion.lookahead(lp.tokens, char, previous, invalidIdentifier, stack)
	return char, terminal
}

func (c *completionCapture) lookahead(tokens *tokenCollector, char, previous int, invalidIdentifier bool, stack []yySymType) {
	if char == 0 {
		c.tail = slices.Clone(stack)
	}
	if c.stack != nil {
		return
	}
	i := len(tokens.spans)
	if i > previous {
		tok := tokens.spans[i-1]
		if tok.terminal == char {
			i--
			switch {
			case char == STRING && tok.Start < c.offset && c.offset < tok.End:
				c.start, c.end, c.quoted = tok.Start+1, tok.End-1, true
			case char == ERROR && tokens.source[tok.Start:tok.End] == "\"" && tok.Start < c.offset &&
				!strings.ContainsRune(tokens.source[tok.End:c.offset], '\n'):
				c.start, c.end, c.quoted = tok.End, len(tokens.source), true
				c.unclosed = true
				if newline := strings.IndexByte(tokens.source[c.offset:], '\n'); newline >= 0 {
					c.end = c.offset + newline
				}
			case tok.Start <= c.offset && c.offset <= tok.End && (completionWord(char) || invalidIdentifier):
				c.start, c.end = tok.Start, tok.End
			case tok.Start < c.offset:
				return
			}
		}
	}
	c.stack, c.anchor = slices.Clone(stack), i
}

func completionWord(terminal int) bool {
	if terminal == IDENTIFIER || terminal == CAPITALIZED_IDENTIFIER {
		return true
	}
	return slices.ContainsFunc(completionWords[:], func(word completionKeyword) bool { return word.terminal == terminal })
}

// IsResourceFieldIdentifier reports whether a registered field name can be
// written as the resource field production's unqualified IDENTIFIER.
func IsResourceFieldIdentifier(name string) bool {
	return !strings.ContainsRune(name, '.') && langUtil.ValidateVarName(name) == nil &&
		!slices.ContainsFunc(completionWords[:], func(word completionKeyword) bool { return word.text == name })
}

func lastTerminal(tokens []TokenSpan) int {
	if len(tokens) == 0 {
		return 0
	}
	return tokens[len(tokens)-1].terminal
}

// The grammar allows spaces between tokens. Reconstruct the qualifier from
// the terminals and their source spans instead of assuming byte adjacency.
func completionQualifier(source string, before []TokenSpan, separator int) (string, []TokenSpan) {
	i := len(before)
	for i >= 2 && before[i-1].terminal == separator && completionWord(before[i-2].terminal) {
		i -= 2
	}
	if i == len(before) {
		return "", before
	}
	var name strings.Builder
	for _, token := range before[i:] {
		name.WriteString(source[token.Start:token.End])
	}
	return name.String(), before[:i]
}

type completionKeyword struct {
	terminal int
	text     string
}

// completionStack runs syntax-only probes against the exact automaton tables
// used by yyParse, without re-running reductions' Go actions. The real parser
// already did error recovery before this stack was captured; probes must not
// recover, since recovery would turn an invalid candidate into a valid one.
type completionStack []yySymType

func (s completionStack) accepts(terminals ...int) bool {
	var local [48]int
	states := local[:0]
	for _, v := range s {
		states = append(states, v.yys)
	}
	for _, terminal := range terminals {
		token := int(yyTok2[terminal-yyPrivate])
		for {
			state := states[len(states)-1]
			if base := int(yyPact[state]); base > yyFlag && base+token >= 0 && base+token < yyLast {
				if next := int(yyAct[base+token]); int(yyChk[next]) == token {
					states = append(states, next)
					break
				}
			}
			action := int(yyDef[state])
			if action == -2 {
				i := 0
				for yyExca[i] != -1 || int(yyExca[i+1]) != state {
					i += 2
				}
				i += 2
				for yyExca[i] >= 0 && int(yyExca[i]) != token {
					i += 2
				}
				action = int(yyExca[i+1])
			}
			if action <= 0 {
				return false
			}
			states = states[:len(states)-int(yyR2[action])]
			lhs := int(yyR1[action])
			base := int(yyPgo[lhs])
			next := base + states[len(states)-1] + 1
			if next >= yyLast || int(yyChk[yyAct[next]]) != -lhs {
				next = base
			}
			states = append(states, int(yyAct[next]))
		}
	}
	return true
}

func (s completionStack) at(index, terminal int) bool {
	return index >= 0 && index < len(s) && yyChk[s[index].yys] == int16(yyTok2[terminal-yyPrivate])
}

func (s completionStack) resource() (string, interfaces.Expr, []ast.StmtResContents) {
	for i := len(s) - 1; i >= 2; i-- {
		if !s.at(i, OPEN_CURLY) {
			continue
		}
		// resource: colon_identifier expr OPEN_CURLY resource_body CLOSE_CURLY
		if yyChk[s[i-2].yys] < 0 && s[i-2].str != "" && s[i-1].expr != nil {
			var fields []ast.StmtResContents
			if i+1 < len(s) {
				fields = s[i+1].resContents
			}
			return s[i-2].str, s[i-1].expr, fields
		}
		break
	}
	return "", nil, nil
}

func (c *CompletionContext) addUsedFields(contents []ast.StmtResContents, except completionPoint) {
	for _, content := range contents {
		if c.MetaProperty {
			meta, ok := content.(*ast.StmtResMeta)
			if !ok || completionPointOf(meta) == except {
				continue
			}
			if meta.Property != ast.MetaField {
				c.UsedFields[meta.Property] = true
			} else if obj, ok := meta.MetaExpr.(*ast.ExprStruct); ok {
				for _, field := range obj.Fields {
					c.UsedFields[field.Name] = true
				}
			}
		} else if field, ok := content.(*ast.StmtResField); ok && completionPointOf(field) != except {
			c.UsedFields[field.Field] = true
		}
	}
}

// The yacc coordinates match the lexer's rune columns, not LSP's UTF-16.
type completionPoint struct{ row, col int }

func completionPointAt(source string, offset int) completionPoint {
	before := source[:offset]
	return completionPoint{strings.Count(before, "\n"), utf8.RuneCountInString(before[strings.LastIndexByte(before, '\n')+1:])}
}

func completionPointOf(node interface{ Pos() (int, int) }) completionPoint {
	row, col := node.Pos()
	return completionPoint{row, col}
}

func (p completionPoint) before(other completionPoint) bool {
	return p.row < other.row || p.row == other.row && p.col < other.col
}

func (p completionPoint) in(node interfaces.PositionableNode) bool {
	if !node.IsSet() || p.before(completionPointOf(node)) {
		return false
	}
	row, col := node.End()
	return p.before(completionPoint{row, col})
}

func completionScopes(program interfaces.Stmt, stack, tail completionStack, cursor completionPoint) []CompletionScope {
	root := completionPoint{-1, -1}
	frames := map[completionPoint]CompletionScope{root: {}}
	// Lexer/parser error recovery can leave a class or function incomplete.
	// Preserve scope frames still on the stack, then supplement them with
	// complete ASTs when possible (including declarations after the cursor).
	for _, states := range []completionStack{stack, tail} {
		for i := range states {
			if states.at(i, OPEN_CURLY) {
				key := completionPoint{states[i].row, states[i].col}
				if cursor.before(key) {
					continue
				}
				frame := frames[key]
				frame.Args = states.blockArgs(i)
				if i+1 < len(states) {
					if prog, ok := states[i+1].stmt.(*ast.StmtProg); ok {
						frame.Program = prog
					}
				}
				if frame.Program != nil || len(frame.Args) != 0 {
					frames[key] = frame
				}
			}
		}
		if len(states) >= 2 {
			if prog, ok := states[1].stmt.(*ast.StmtProg); ok {
				frames[root] = CompletionScope{Program: prog}
			}
		}
	}
	if prog, ok := program.(*ast.StmtProg); ok {
		frames[root] = CompletionScope{Program: prog}
		for scope := range EditorScopes(prog) {
			if !cursor.in(scope.Body) {
				continue
			}
			key := completionPointOf(scope.Body)
			frame := frames[key]
			if scope.Program != nil {
				frame.Program = scope.Program
			}
			if scope.Args != nil {
				frame.Args = scope.Args
			}
			frames[key] = frame
		}
	}
	keys := make([]completionPoint, 0, len(frames))
	for key := range frames {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b completionPoint) int {
		if a.row != b.row {
			return b.row - a.row
		}
		return b.col - a.col
	})
	out := make([]CompletionScope, 0, len(keys))
	for _, key := range keys {
		out = append(out, frames[key])
	}
	return out
}

// EditorScope describes a nested scope in the written AST. A scope whose
// arguments come from a containing construct can appear twice, once for its
// program and once for those arguments.
type EditorScope struct {
	CompletionScope
	Body  interfaces.PositionableNode
	Class *ast.StmtClass // owner of the arguments for class bodies
}

// EditorScopes visits nested lexical frames in a parsed program. It does not
// include the file scope itself or incomplete frames from the parser stack.
func EditorScopes(program *ast.StmtProg) func(func(EditorScope) bool) {
	return func(yield func(EditorScope) bool) {
		stop := errEditorScopeStop{}
		add := func(body interfaces.Node, args []*interfaces.Arg, class *ast.StmtClass) error {
			located, ok := body.(interfaces.PositionableNode)
			if !ok || !located.IsSet() {
				return nil
			}
			program, _ := body.(*ast.StmtProg)
			scope := EditorScope{Body: located, Class: class, CompletionScope: CompletionScope{Program: program, Args: args}}
			if !yield(scope) {
				return stop
			}
			return nil
		}
		_ = program.Apply(func(node interfaces.Node) error {
			switch node := node.(type) {
			case *ast.StmtProg:
				if node != program {
					return add(node, nil, nil)
				}
			case *ast.StmtFor:
				return add(node.Body, completionLoopArgs(node.Index, node.Value), nil)
			case *ast.StmtForKV:
				return add(node.Body, completionLoopArgs(node.Key, node.Val), nil)
			case *ast.StmtClass:
				return add(node.Body, node.Args, node)
			case *ast.ExprFunc:
				return add(node.Body, node.Args, nil)
			}
			return nil
		})
	}
}

type errEditorScopeStop struct{}

func (errEditorScopeStop) Error() string { return "end of editor scope walk" }

func completionLoopArgs(first, second string) []*interfaces.Arg {
	return []*interfaces.Arg{{Name: first}, {Name: second}}
}

func (s completionStack) blockArgs(open int) []*interfaces.Arg {
	// FOR var_identifier COMMA var_identifier IN expr OPEN_CURLY.
	if (s.at(open-6, FOR) || s.at(open-6, FORKV)) && s.at(open-2, IN) {
		return completionLoopArgs(s[open-5].str, s[open-3].str)
	}
	// Function/class bodies can follow a parenthesized argument list and,
	// for functions, an optional return type.
	i := open - 1
	if i > 0 && s[i].typ != nil {
		i--
	}
	if s.at(i, CLOSE_PAREN) && s.at(i-2, OPEN_PAREN) {
		if s.at(i-3, FUNC_IDENTIFIER) || s.at(i-4, FUNC_IDENTIFIER) || s.at(i-4, CLASS_IDENTIFIER) {
			return s[i-1].args
		}
	}
	return nil
}
