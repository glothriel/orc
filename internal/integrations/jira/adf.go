package jira

import (
	"net/url"
	"strings"
)

// markerURL prefixes the link that carries orc's marker in a comment
// body; .invalid is a reserved top-level domain that never resolves.
const markerURL = "https://orc.invalid/"

// withMarker appends to an ADF document a last paragraph holding only the
// text "orc" linked to markerURL + the (escaped) marker.
func withMarker(doc map[string]any, marker string) map[string]any {
	link := map[string]any{"type": "link", "attrs": map[string]any{"href": markerURL + url.PathEscape(marker)}}
	text := map[string]any{"type": "text", "text": "orc", "marks": []any{link}}
	content, _ := doc["content"].([]any)
	doc["content"] = append(content, map[string]any{"type": "paragraph", "content": []any{text}})
	return doc
}

// markerOf returns the orc marker carried by an ADF value (a link to
// markerURL anywhere in it), "" when there is none.
func markerOf(n any) string {
	switch v := n.(type) {
	case []any:
		for _, c := range v {
			if m := markerOf(c); m != "" {
				return m
			}
		}
	case map[string]any:
		if m := linkMarker(v); m != "" {
			return m
		}
		return markerOf(v["content"])
	}
	return ""
}

// linkMarker returns the marker of a text node linked to markerURL.
func linkMarker(node map[string]any) string {
	marks, _ := node["marks"].([]any)
	for _, mk := range marks {
		m, _ := mk.(map[string]any)
		attrs, _ := m["attrs"].(map[string]any)
		href, _ := attrs["href"].(string)
		if m["type"] != "link" || !strings.HasPrefix(href, markerURL) {
			continue
		}
		if marker, err := url.PathUnescape(strings.TrimPrefix(href, markerURL)); err == nil {
			return marker
		}
	}
	return ""
}

// TextOf extracts the plain text of an Atlassian Document Format value:
// text nodes are concatenated, hard breaks become newlines and block
// nodes are separated by newlines; orc's marker link is left out. A plain
// string is returned as is.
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
			if linkMarker(v) == "" {
				s, _ := v["text"].(string)
				b.WriteString(s)
			}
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
