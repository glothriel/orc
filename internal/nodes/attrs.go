package nodes

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"orc/internal/core"
)

// problem builds a problem located at the attribute line (or the node).
func problem(spec core.NodeSpec, attrName, format string, args ...any) core.Problem {
	line := spec.Line
	if l, ok := spec.Lines[attrName]; ok && attrName != "" {
		line = l
	}
	return core.Problem{Line: line, Message: fmt.Sprintf("node %q: ", spec.ID) + fmt.Sprintf(format, args...)}
}

// checkAttrs reports unknown, missing and mistyped attributes.
func checkAttrs(spec core.NodeSpec, attrs []core.Key) []core.Problem {
	var probs []core.Problem
	known := map[string]core.Key{}
	for _, a := range attrs {
		known[a.Name] = a
		if _, ok := spec.Attrs[a.Name]; a.Required && !ok {
			probs = append(probs, problem(spec, "", "missing required attribute %q", a.Name))
		}
	}
	names := make([]string, 0, len(spec.Attrs))
	for k := range spec.Attrs {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, name := range names {
		a, ok := known[name]
		if !ok {
			probs = append(probs, problem(spec, name, "unknown attribute %q for type %s", name, spec.Type))
			continue
		}
		if !hasKind(spec.Attrs[name], a.Kind) {
			probs = append(probs, problem(spec, name, "attribute %q must be %s", name, a.Kind))
		}
	}
	return probs
}

func hasKind(v any, k core.Kind) bool {
	switch k {
	case core.KindString:
		_, ok := v.(string)
		return ok
	case core.KindStringList:
		_, ok := stringList(v)
		return ok
	case core.KindMap:
		_, ok := v.(map[string]any)
		return ok
	case core.KindBool:
		_, ok := v.(bool)
		return ok
	case core.KindDuration:
		s, ok := v.(string)
		if !ok {
			return false
		}
		if strings.Contains(s, "{{") {
			return true
		}
		_, err := parseDuration(s)
		return err == nil
	default:
		return true
	}
}

func stringList(v any) ([]string, bool) {
	list, ok := v.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, 0, len(list))
	for _, x := range list {
		s, ok := x.(string)
		if !ok {
			return nil, false
		}
		out = append(out, s)
	}
	return out, true
}

func stringOrList(v any) ([]string, bool) {
	if s, ok := v.(string); ok {
		return []string{s}, true
	}
	return stringList(v)
}

// noSandbox reports a sandbox setting on a type that does not run a job.
func noSandbox(spec core.NodeSpec) []core.Problem {
	if spec.Sandbox == nil {
		return nil
	}
	return []core.Problem{problem(spec, "sandbox", "type %s does not accept sandbox", spec.Type)}
}

// noWorkspace reports a workspace override on a type that does not run
// on a worker.
func noWorkspace(spec core.NodeSpec) []core.Problem {
	if spec.Workspace == nil {
		return nil
	}
	return []core.Problem{problem(spec, "workspace", "type %s does not accept workspace", spec.Type)}
}

// parseDuration parses Go durations plus a whole-day suffix "d".
func parseDuration(s string) (time.Duration, error) {
	if days, ok := strings.CutSuffix(s, "d"); ok {
		n, err := strconv.Atoi(days)
		if err != nil || n <= 0 {
			return 0, fmt.Errorf("invalid duration %q", s)
		}
		return time.Duration(n) * 24 * time.Hour, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("invalid duration %q", s)
	}
	return d, nil
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ParseRenderedDuration parses a rendered timeout: like parseDuration, but
// zero and negative values are valid (the timer is over at once).
func ParseRenderedDuration(s string) (time.Duration, error) {
	if days, ok := strings.CutSuffix(s, "d"); ok {
		n, err := strconv.Atoi(days)
		if err != nil {
			return 0, fmt.Errorf("invalid duration %q", s)
		}
		return time.Duration(n) * 24 * time.Hour, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("invalid duration %q", s)
	}
	return d, nil
}
