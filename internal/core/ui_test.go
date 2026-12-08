package core_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
)

func TestValidateUIEntry(t *testing.T) {
	ok := core.UIEntry{System: "github", Kind: "pr", Label: "PR", Icon: []string{"M0 0L10 10z", "m1.5-2 3 4Z"}}
	require.NoError(t, core.ValidateUIEntry(ok))
	for name, mut := range map[string]func(*core.UIEntry){
		"no system": func(e *core.UIEntry) { e.System = "" },
		"no label":  func(e *core.UIEntry) { e.Label = "" },
		"no icon":   func(e *core.UIEntry) { e.Icon = nil },
		"svg":       func(e *core.UIEntry) { e.Icon = []string{`<svg><path d="M0 0"/></svg>`} },
		"script":    func(e *core.UIEntry) { e.Icon = []string{"M0 0 alert(1)"} },
		"no move":   func(e *core.UIEntry) { e.Icon = []string{"10 10"} },
		"blank":     func(e *core.UIEntry) { e.Icon = []string{" "} },
	} {
		t.Run(name, func(t *testing.T) {
			e := ok
			mut(&e)
			require.Error(t, core.ValidateUIEntry(e))
		})
	}
}
