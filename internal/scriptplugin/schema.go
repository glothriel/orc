package scriptplugin

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"orc/internal/core"
	"orc/internal/secret"
)

// formatRef marks a string as a secret ref in a configSchema.
const formatRef = "ref"

// schema is a JSON Schema exported by a script.
type schema struct {
	// doc is the schema as plain JSON values.
	doc map[string]any
	// raw is the schema as JSON, which compile reads.
	raw []byte
}

// newSchema checks that v is a JSON Schema object that compiles.
func newSchema(v any) (*schema, error) {
	doc, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("is not a JSON Schema object")
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("is not JSON: %w", err)
	}
	s := &schema{doc: doc, raw: raw}
	if _, err := s.compile(func(string) error { return nil }); err != nil {
		return nil, err
	}
	return s, nil
}

// compile compiles the schema; check judges the values of format "ref".
func (s *schema) compile(check func(string) error) (*jsonschema.Schema, error) {
	c := jsonschema.NewCompiler()
	c.AssertFormat()
	c.RegisterFormat(&jsonschema.Format{Name: formatRef, Validate: func(v any) error {
		str, ok := v.(string)
		if !ok {
			return nil
		}
		return check(str)
	}})
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(s.raw))
	if err != nil {
		return nil, fmt.Errorf("is not JSON: %w", err)
	}
	if err := c.AddResource("schema.json", inst); err != nil {
		return nil, fmt.Errorf("does not compile: %w", err)
	}
	sch, err := c.Compile("schema.json")
	if err != nil {
		return nil, fmt.Errorf("does not compile: %w", err)
	}
	return sch, nil
}

// hasRef reports whether a "format": "ref" occurs anywhere in the schema.
func (s *schema) hasRef() bool { return containsRef(s.doc) }

func containsRef(v any) bool {
	switch x := v.(type) {
	case map[string]any:
		if f, ok := x["format"].(string); ok && f == formatRef {
			return true
		}
		for _, e := range x {
			if containsRef(e) {
				return true
			}
		}
	case []any:
		for _, e := range x {
			if containsRef(e) {
				return true
			}
		}
	}
	return false
}

// emptyConfigSchema is the schema of a plugin without a configSchema: no
// keys are accepted.
func emptyConfigSchema() *schema {
	s, err := newSchema(map[string]any{"type": "object", "additionalProperties": false})
	if err != nil {
		panic(err)
	}
	return s
}

// decode strictly decodes the node (a value from the plugin's config node)
// against the schema: unknown keys and wrong types are errors, refs are
// checked with refs (nil skips them) and defaults are filled.
// decode also returns the values of the keys of format "ref".
func (s *schema) decode(node any, refs *secret.Checker) (map[string]any, []string, error) {
	var found []string
	check := func(v string) error {
		found = append(found, v)
		if refs != nil {
			return refs.Check(v)
		}
		return nil
	}
	sch, err := s.compile(check)
	if err != nil {
		return nil, nil, err
	}
	if node == nil {
		node = map[string]any{}
	}
	b, err := json.Marshal(node)
	if err != nil {
		return nil, nil, fmt.Errorf("is not JSON: %w", err)
	}
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(b))
	if err != nil {
		return nil, nil, fmt.Errorf("is not JSON: %w", err)
	}
	if err := sch.Validate(inst); err != nil {
		return nil, nil, fmt.Errorf("%w", err)
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, nil, fmt.Errorf("is not an object")
	}
	if out == nil {
		out = map[string]any{}
	}
	fillDefaults(s.doc, out)
	return out, found, nil
}

// fillDefaults sets the defaults of the schema's properties that obj lacks,
// and descends into objects and arrays of objects.
func fillDefaults(sch map[string]any, obj map[string]any) {
	props, _ := sch["properties"].(map[string]any)
	for name, p := range props {
		ps, ok := p.(map[string]any)
		if !ok {
			continue
		}
		if _, set := obj[name]; !set {
			if d, ok := ps["default"]; ok {
				obj[name] = d
			}
		}
		switch v := obj[name].(type) {
		case map[string]any:
			fillDefaults(ps, v)
		case []any:
			if items, ok := ps["items"].(map[string]any); ok {
				for _, e := range v {
					if m, ok := e.(map[string]any); ok {
						fillDefaults(items, m)
					}
				}
			}
		}
	}
}

// keys flattens the schema into config keys for the reference docs: path,
// type and a doc of the description, "Required." and the default.
func (s *schema) keys() []core.ConfigKey {
	var out []core.ConfigKey
	collectKeys(s.doc, "", &out)
	return out
}

func collectKeys(sch map[string]any, prefix string, out *[]core.ConfigKey) {
	props, _ := sch["properties"].(map[string]any)
	required := map[string]bool{}
	if req, ok := sch["required"].([]any); ok {
		for _, r := range req {
			if n, ok := r.(string); ok {
				required[n] = true
			}
		}
	}
	names := make([]string, 0, len(props))
	for n := range props {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		ps, ok := props[n].(map[string]any)
		if !ok {
			continue
		}
		path := prefix + n
		*out = append(*out, core.ConfigKey{Path: path, Type: typeOf(ps), Doc: docOf(ps, required[n])})
		switch {
		case ps["properties"] != nil:
			collectKeys(ps, path+".", out)
		case isType(ps, "array"):
			if items, ok := ps["items"].(map[string]any); ok && items["properties"] != nil {
				collectKeys(items, path+"[].", out)
			}
		case ps["additionalProperties"] != nil:
			if ap, ok := ps["additionalProperties"].(map[string]any); ok && ap["properties"] != nil {
				collectKeys(ap, path+".<name>.", out)
			}
		}
	}
}

func isType(ps map[string]any, t string) bool {
	switch v := ps["type"].(type) {
	case string:
		return v == t
	case []any:
		for _, e := range v {
			if e == t {
				return true
			}
		}
	}
	return false
}

func typeOf(ps map[string]any) string {
	if ps["format"] == formatRef {
		return "ref"
	}
	switch v := ps["type"].(type) {
	case string:
		return v
	case []any:
		var ts []string
		for _, e := range v {
			if s, ok := e.(string); ok {
				ts = append(ts, s)
			}
		}
		return strings.Join(ts, " or ")
	}
	return "any"
}

func docOf(ps map[string]any, required bool) string {
	doc := strings.TrimSpace(fmt.Sprint(orEmpty(ps["description"])))
	if required {
		doc = strings.TrimSpace(doc + " Required.")
	}
	if d, ok := ps["default"]; ok {
		b, _ := json.Marshal(d)
		doc = strings.TrimSpace(doc + " Default " + string(b) + ".")
	}
	if doc == "" {
		doc = "No description."
	}
	return doc
}

func orEmpty(v any) any {
	if v == nil {
		return ""
	}
	return v
}

// fields flattens the top-level properties of a schema into event data
// fields.
func (s *schema) fields() []core.Field {
	props, _ := s.doc["properties"].(map[string]any)
	names := make([]string, 0, len(props))
	for n := range props {
		names = append(names, n)
	}
	sort.Strings(names)
	out := make([]core.Field, 0, len(names))
	for _, n := range names {
		ps, _ := props[n].(map[string]any)
		d, _ := ps["description"].(string)
		out = append(out, core.Field{Name: n, Type: typeOf(ps), Meaning: d})
	}
	return out
}
