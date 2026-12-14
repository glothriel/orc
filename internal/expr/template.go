package expr

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// segment is a literal part or an expression of a template string.
type segment struct {
	text   string
	isExpr bool
}

// parseTemplate splits s into literal and {{ expression }} segments.
func parseTemplate(s string) ([]segment, error) {
	var segs []segment
	rest := s
	for {
		i := strings.Index(rest, "{{")
		if i < 0 {
			if rest != "" {
				segs = append(segs, segment{text: rest})
			}
			return segs, nil
		}
		if i > 0 {
			segs = append(segs, segment{text: rest[:i]})
		}
		rest = rest[i+2:]
		j := strings.Index(rest, "}}")
		if j < 0 {
			return nil, fmt.Errorf("unclosed {{ in %q", s)
		}
		code := strings.TrimSpace(rest[:j])
		if code == "" {
			return nil, fmt.Errorf("empty expression in %q", s)
		}
		segs = append(segs, segment{text: code, isExpr: true})
		rest = rest[j+2:]
	}
}

// isTemplate reports whether s contains a {{ expression.
func isTemplate(s string) bool {
	return strings.Contains(s, "{{")
}

var nodeRefRe = regexp.MustCompile(`(?:^|[^.\w$])nodes\s*(?:\.\s*([A-Za-z_$][\w$]*)|\[\s*(?:"([^"]*)"|'([^']*)')\s*\])`)

// nodeRefs returns node ids referenced as nodes.X or nodes["X"], sorted
// and unique.
func nodeRefs(src string) []string {
	seen := map[string]bool{}
	for _, m := range nodeRefRe.FindAllStringSubmatch(src, -1) {
		for _, g := range m[1:] {
			if g != "" {
				seen[g] = true
			}
		}
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
