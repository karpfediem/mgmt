// SPDX-License-Identifier: GPL-3.0-only
// Copyright (C) karpfen
// Based on the documentation renderer in mcl-lsp/hover_documentation.go.

package lsp

import (
	"strconv"
	"strings"
)

const (
	hoverMarkdown  = "markdown"
	hoverPlainText = "plaintext"
)

func preferredDocumentationFormat(formats []string) string {
	for _, format := range formats {
		if format == hoverMarkdown || format == hoverPlainText {
			return format
		}
	}
	return hoverMarkdown
}

type hoverCard struct {
	format string
	text   strings.Builder
}

func newHoverCard(format, definition, summary string) *hoverCard {
	card := &hoverCard{format: format}
	if format == hoverMarkdown {
		card.text.WriteString("```mcl\n")
	}
	card.text.WriteString(definition)
	if format == hoverMarkdown {
		card.text.WriteString("\n```")
	}
	if summary := strings.TrimSpace(summary); summary != "" {
		if format == hoverPlainText {
			summary = strings.ReplaceAll(summary, "`", "")
		}
		card.text.WriteString("\n\n")
		card.text.WriteString(summary)
	}
	return card
}

func (c *hoverCard) code(value string) {
	if c.format == hoverMarkdown {
		c.text.WriteByte('`')
	}
	c.text.WriteString(value)
	if c.format == hoverMarkdown {
		c.text.WriteByte('`')
	}
}

func (c *hoverCard) label(label string, metadata bool) {
	c.text.WriteString("\n\n")
	if c.format == hoverMarkdown {
		c.text.WriteString("**")
	}
	c.text.WriteString(label)
	if metadata {
		c.text.WriteByte(':')
	}
	if c.format == hoverMarkdown {
		c.text.WriteString("**")
		if !metadata {
			c.text.WriteByte('\n')
		}
	} else if !metadata {
		c.text.WriteByte(':')
	}
}

func (c *hoverCard) metadata(label, value string, code bool) {
	if value == "" {
		return
	}
	c.label(label, true)
	c.text.WriteByte(' ')
	if code {
		c.code(value)
	} else {
		c.text.WriteString(value)
	}
}

func (c *hoverCard) entry(name, detail string) {
	c.text.WriteString("\n- ")
	c.code(name)
	if detail != "" {
		c.text.WriteString(" (")
		c.code(detail)
		c.text.WriteByte(')')
	}
}

func (c *hoverCard) source(file string, line int) {
	if file == "" {
		return
	}
	if line > 0 {
		file += ":" + strconv.Itoa(line)
	}
	c.metadata("Source", file, true)
}

func (c *hoverCard) markup() markupContent {
	return markupContent{Kind: c.format, Value: c.text.String()}
}

func (c *hoverCard) result(text string, span docSpan) hover {
	start := advancePosition(text, 0, span.start, position{})
	end := advancePosition(text, span.start, span.end, start)
	return hover{Contents: c.markup(), Range: &sourceRange{Start: start, End: end}}
}

func (t docTarget) card(format string) *hoverCard {
	if format == "" {
		format = hoverMarkdown
	}
	switch {
	case t.Symbol != nil:
		symbol := t.Symbol
		if symbol.classContract != nil {
			if card := includeContractCard(symbol.classContract(), t.written, format); card != nil {
				card.metadata("Module", t.Module.ImportPath, true)
				card.source(symbol.SourceFile, symbol.SourceLine)
				return card
			}
		}
		card := newHoverCard(format, catalogSymbolDefinition(t.written, symbol), symbol.Summary)
		if t.Module != nil {
			card.metadata("Kind", "Stdlib "+catalogSymbolKind(symbol), false)
			card.metadata("Module", t.Module.ImportPath, true)
		} else {
			card.metadata("Kind", "Builtin "+catalogSymbolKind(symbol), false)
		}
		if symbol.variableType != nil {
			card.metadata("Type", symbol.variableType(), true)
		}
		card.source(symbol.SourceFile, symbol.SourceLine)
		return card
	case t.Module != nil:
		return t.Module.card(format, "Stdlib module", t.written, "", t.Module.SourceDir)
	case t.Field != nil:
		field := t.Field
		if t.Resource == nil {
			card := newHoverCard(format, "Meta:"+field.Name, field.Summary)
			card.metadata("Kind", "Resource meta-parameter", false)
			card.metadata("Type", field.Type, true)
			card.source(field.SourceFile, field.SourceLine)
			return card
		}
		definition := field.Name
		if field.Type != "" {
			definition += " " + field.Type
		}
		card := newHoverCard(format, definition, field.Summary)
		card.metadata("Kind", "Resource field", false)
		card.metadata("Resource", t.Resource.Kind, true)
		if field.Required != nil {
			if *field.Required {
				card.metadata("Required", "Yes", false)
			} else {
				card.metadata("Required", "No (optional or defaulted)", false)
			}
		}
		card.source(field.SourceFile, field.SourceLine)
		return card
	case t.Resource != nil:
		resource := t.Resource
		definition := t.written
		if definition == "" {
			definition = resource.Kind
		}
		card := newHoverCard(format, definition, resource.Summary)
		card.metadata("Kind", "Resource", false)
		card.metadata("Go type", resource.TypeName, true)
		card.source(resource.SourceFile, resource.SourceLine)
		if len(resource.Fields) > 0 {
			card.label("Fields", false)
			for i := range resource.Fields {
				field := &resource.Fields[i]
				card.entry(field.Name, field.Type)
			}
		}
		return card
	case t.kind == docMetaNamespace:
		card := newHoverCard(format, "Meta", "Configure how the engine manages this resource.")
		card.metadata("Kind", "Resource meta-parameters", false)
		card.label("Fields", false)
		for _, field := range nativeCatalog().metaFields {
			card.entry(field.Name, field.Type)
		}
		return card
	case t.kind == docRelationship:
		card := newHoverCard(format, t.written, "")
		card.metadata("Kind", "Resource relationship", false)
		return card
	default:
		return nil
	}
}

func (m *docModule) card(format, kind, alias, summary, source string) *hoverCard {
	definition := "import " + strconv.Quote(m.ImportPath)
	if alias != "" {
		definition += " as " + alias
	}
	card := newHoverCard(format, definition, summary)
	card.metadata("Kind", kind, false)
	card.metadata("Default namespace", m.DefaultNamespace, true)
	card.source(source, 0)
	if len(m.Symbols) > 0 {
		card.label("Symbols", false)
		const limit = 20
		for i := range m.Symbols[:min(limit, len(m.Symbols))] {
			symbol := &m.Symbols[i]
			card.entry(symbol.Name, catalogSymbolKind(symbol))
		}
		if len(m.Symbols) > limit {
			card.text.WriteString("\n\n" + strconv.Itoa(len(m.Symbols)-limit) + " more symbols.")
		}
	}
	return card
}

func catalogSymbolDefinition(written string, symbol *docSymbol) string {
	if symbol.Kind == "class" {
		return "class " + written + symbol.classParameters
	}
	if symbol.Kind != "function" {
		return written
	}
	heading := "func " + written
	if symbol.signatures == nil {
		return heading
	}
	signatures := symbol.signatures()
	if len(signatures) == 0 {
		return heading
	}
	var definition strings.Builder
	for i, signature := range signatures {
		if i > 0 {
			definition.WriteByte('\n')
		}
		definition.WriteString(heading)
		definition.WriteString(strings.TrimPrefix(signature, "func"))
	}
	return definition.String()
}

func catalogSymbolKind(symbol *docSymbol) string {
	if symbol.Kind == "var" {
		return "variable"
	}
	return symbol.Kind
}

