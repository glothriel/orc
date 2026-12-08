package core

import (
	"fmt"
	"regexp"
	"strings"
)

// UIVersion is the version of the plugin UI metadata shape.
const UIVersion = 1

// UIEntry is how the UI shows a system or a kind of link: a label and an
// icon as SVG path data (one `d` string per path).
type UIEntry struct {
	System string
	Kind   string
	Label  string
	Icon   []string
}

// pathData matches the characters of SVG path data: commands, numbers,
// separators. Anything else (tags, quotes, letters outside the commands)
// is rejected.
var (
	pathData    = regexp.MustCompile(`^[MmLlHhVvCcSsQqTtAaZz0-9eE.,+\- \t\r\n]+$`)
	pathCommand = regexp.MustCompile(`^\s*[Mm]`)
)

// ValidateUIEntry reports an entry that has no system or label, or whose
// icon is not SVG path data.
func ValidateUIEntry(e UIEntry) error {
	if e.System == "" {
		return fmt.Errorf("ui entry: system is empty")
	}
	if e.Label == "" {
		return fmt.Errorf("ui entry %s/%s: label is empty", e.System, e.Kind)
	}
	if len(e.Icon) == 0 {
		return fmt.Errorf("ui entry %s/%s: icon is empty", e.System, e.Kind)
	}
	for i, d := range e.Icon {
		if strings.TrimSpace(d) == "" || !pathData.MatchString(d) || !pathCommand.MatchString(d) {
			return fmt.Errorf("ui entry %s/%s: icon %d is not SVG path data", e.System, e.Kind, i)
		}
	}
	return nil
}
