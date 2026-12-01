package dsl_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/dsl"
)

func TestValidateInput(t *testing.T) {
	v := dsl.NewInputValidator()
	inline := core.Definition{Input: map[string]any{"type": "object", "required": []any{"issue"},
		"properties": map[string]any{"issue": map[string]any{"type": "string"}}}}
	ref := core.Definition{Input: map[string]any{"$ref": "schemas/in.json"},
		Files: map[string]string{"schemas/in.json": `{"type":"object","required":["n"],"properties":{"n":{"type":"integer"}}}`, "prompts/x.md": "x"}}
	for _, tc := range []struct {
		name  string
		def   core.Definition
		input map[string]any
		ok    bool
	}{
		{"no schema", core.Definition{}, map[string]any{"x": 1}, true},
		{"inline ok", inline, map[string]any{"issue": "ABC-1"}, true},
		{"inline missing", inline, map[string]any{}, false},
		{"inline type", inline, map[string]any{"issue": 3}, false},
		{"ref ok", ref, map[string]any{"n": 3}, true},
		{"ref bad", ref, map[string]any{"n": 3.5}, false},
		{"broken schema file", core.Definition{Input: map[string]any{"$ref": "schemas/b.json"}, Files: map[string]string{"schemas/b.json": "{"}}, nil, false},
		{"missing ref", core.Definition{Input: map[string]any{"$ref": "schemas/none.json"}}, nil, false},
		{"bad schema", core.Definition{Input: map[string]any{"type": 5}}, nil, false},
		{"unencodable input", inline, map[string]any{"issue": func() {}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := v.ValidateInput(tc.def, tc.input)
			if tc.ok {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}
}
