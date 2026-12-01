package jira

import "strings"

// TextOf extracts the plain text of an Atlassian Document Format value:
// text nodes are concatenated, hard breaks become newlines and block
// nodes are separated by newlines. A plain string is returned as is.
func TextOf(doc any) string {
	var b strings.Builder
	walk(doc, &b)
	return strings.TrimSpace(b.String())
}

func walk(n any, b *strings.Builder) {
	switch v := n.(type) {
	case string:
		b.WriteString(v)
	case []any:
		for _, c := range v {
			walk(c, b)
		}
	case map[string]any:
		switch v["type"] {
		case "text":
			s, _ := v["text"].(string)
			b.WriteString(s)
			return
		case "hardBreak":
			b.WriteString("\n")
			return
		}
		walk(v["content"], b)
		switch v["type"] {
		case "paragraph", "heading", "listItem", "codeBlock", "blockquote":
			b.WriteString("\n")
		}
	}
}

// Doc converts plain text to an ADF document: paragraphs at blank lines,
// hard breaks at single newlines.
func Doc(text string) map[string]any {
	content := []any{}
	for _, para := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n\n") {
		if strings.TrimSpace(para) == "" {
			continue
		}
		var inline []any
		for i, line := range strings.Split(para, "\n") {
			if i > 0 {
				inline = append(inline, map[string]any{"type": "hardBreak"})
			}
			if line != "" {
				inline = append(inline, map[string]any{"type": "text", "text": line})
			}
		}
		content = append(content, map[string]any{"type": "paragraph", "content": inline})
	}
	return map[string]any{"type": "doc", "version": 1, "content": content}
}
