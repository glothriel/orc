package dsl

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"orc/internal/core"
)

// InputValidator validates workflow run inputs against the definition input
// schema (inline, or a $ref to schemas/).
type InputValidator struct{}

// NewInputValidator returns the validator.
func NewInputValidator() InputValidator { return InputValidator{} }

// ValidateInput returns an error describing why input does not match the
// input schema; a definition without input accepts anything.
func (InputValidator) ValidateInput(def core.Definition, input map[string]any) error {
	if def.Input == nil {
		return nil
	}
	c := jsonschema.NewCompiler()
	names := make([]string, 0, len(def.Files))
	for name := range def.Files {
		if strings.HasPrefix(name, "schemas/") {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		doc, err := jsonschema.UnmarshalJSON(strings.NewReader(def.Files[name]))
		if err != nil {
			return fmt.Errorf("schema %s: %w", name, err)
		}
		if err := c.AddResource("mem:///"+name, doc); err != nil {
			return fmt.Errorf("schema %s: %w", name, err)
		}
	}
	schema, err := toJSONValue(def.Input)
	if err != nil {
		return err
	}
	if err := c.AddResource("mem:///input.json", schema); err != nil {
		return fmt.Errorf("input schema: %w", err)
	}
	sch, err := c.Compile("mem:///input.json")
	if err != nil {
		return fmt.Errorf("input schema: %w", err)
	}
	v, err := toJSONValue(input)
	if err != nil {
		return err
	}
	if err := sch.Validate(v); err != nil {
		return fmt.Errorf("input: %w", err)
	}
	return nil
}

func toJSONValue(v any) (any, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("encode: %w", err)
	}
	out, err := jsonschema.UnmarshalJSON(bytes.NewReader(b))
	if err != nil {
		return nil, fmt.Errorf("decode: %w", err)
	}
	return out, nil
}
