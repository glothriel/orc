package core

import (
	"fmt"
	"reflect"
	"strings"
	"time"
)

// Kind is the type of a node key's value.
type Kind int

// The kinds of a node key.
const (
	KindString Kind = iota
	KindStringList
	KindMap
	KindAny
	KindDuration
	KindBool
)

func kindNames() []string {
	return []string{"string", "string list", "mapping", "any", "duration", "bool"}
}

// String is the phrase of the validation messages.
func (k Kind) String() string {
	return [...]string{"a string", "a list of strings", "a mapping", "any value", "a duration (e.g. 30m, 14d)", "true or false"}[k]
}

// MarshalText marshals a kind as its short name.
func (k Kind) MarshalText() ([]byte, error) {
	names := kindNames()
	if k < 0 || int(k) >= len(names) {
		return nil, fmt.Errorf("unknown kind %d", int(k))
	}
	return []byte(names[k]), nil
}

// UnmarshalText reads the short name of a kind.
func (k *Kind) UnmarshalText(b []byte) error {
	for i, n := range kindNames() {
		if n == string(b) {
			*k = Kind(i)
			return nil
		}
	}
	return fmt.Errorf("unknown kind %q", b)
}

// Key is one attribute of a node, declared once: validation and docs read it.
type Key struct {
	Name     string `json:"name"`
	Kind     Kind   `json:"kind"`
	Required bool   `json:"required,omitempty"`
	// Templated says the value is rendered as a template.
	Templated bool   `json:"templated,omitempty"`
	Default   string `json:"default,omitempty"`
	Meaning   string `json:"meaning,omitempty"`
}

// Port is one port of a node; When says in words when a conditional port
// is used and is empty for a fixed one.
type Port struct {
	Name string `json:"name"`
	When string `json:"when,omitempty"`
}

// Field is one named, typed value: an output of a node or a data field of an
// event.
type Field struct {
	Name    string `json:"name"`
	Type    string `json:"type"`
	Meaning string `json:"meaning,omitempty"`
}

// NodeDef defines a node type.
type NodeDef struct {
	Type    string  `json:"type"`
	Summary string  `json:"summary"`
	Keys    []Key   `json:"keys,omitempty"`
	Ports   []Port  `json:"ports,omitempty"`
	Outputs []Field `json:"outputs,omitempty"`
	// Where says where the node runs ("control plane" or "worker").
	Where string `json:"where,omitempty"`
	// Prose is the hand-written text merged into the page.
	Prose func() string `json:"-"`
}

// PortNames returns the names of the declared ports.
func (d NodeDef) PortNames() []string {
	out := make([]string, len(d.Ports))
	for i, p := range d.Ports {
		out[i] = p.Name
	}
	return out
}

// EventDef defines an event type.
type EventDef struct {
	Type    string        `json:"type"`
	Summary string        `json:"summary"`
	Data    []Field       `json:"data,omitempty"`
	Prose   func() string `json:"-"`
}

// ToolDef defines a worker tool.
type ToolDef struct {
	Name    string `json:"name"`
	Summary string `json:"summary"`
	Params  []Key  `json:"params,omitempty"`
	// Proxies are the names of the proxies the tool's MCP tools may call.
	Proxies []string      `json:"proxies,omitempty"`
	Prose   func() string `json:"-"`
}

// ConfigDef defines a config section: the keys come from the Go struct that
// the strict decoder fills, by KeysOf.
type ConfigDef struct {
	// File is the config file (orc.yaml, worker.yaml).
	File string `json:"file"`
	// Path is the section within the file, empty for the whole file.
	Path    string `json:"path,omitempty"`
	Summary string `json:"summary"`
	// Struct is a value of the struct type (or a pointer to it) the decoder
	// fills; it is not marshalled.
	Struct any `json:"-"`
	// Keys are the keys of a config that has no Go struct (a script
	// plugin's configSchema); used when Struct is nil.
	Keys  []ConfigKey   `json:"-"`
	Prose func() string `json:"-"`
}

// ProxyDef defines a proxy.
type ProxyDef struct {
	Name    string        `json:"name"`
	Summary string        `json:"summary"`
	Prose   func() string `json:"-"`
}

// FunctionDef defines a script function.
type FunctionDef struct {
	Name    string        `json:"name"`
	Summary string        `json:"summary"`
	Args    []Field       `json:"args,omitempty"`
	Returns string        `json:"returns,omitempty"`
	Prose   func() string `json:"-"`
}

// StoreDef defines a secret store.
type StoreDef struct {
	Name    string        `json:"name"`
	Summary string        `json:"summary"`
	Prose   func() string `json:"-"`
}

// Definitions is everything one plugin, or the core, defines.
type Definitions struct {
	Nodes     []NodeDef     `json:"nodes,omitempty"`
	Events    []EventDef    `json:"events,omitempty"`
	Tools     []ToolDef     `json:"tools,omitempty"`
	Configs   []ConfigDef   `json:"configs,omitempty"`
	Proxies   []ProxyDef    `json:"proxies,omitempty"`
	Functions []FunctionDef `json:"functions,omitempty"`
	Stores    []StoreDef    `json:"stores,omitempty"`
	// Prose is the plugin-level text of the plugin's page.
	Prose func() string `json:"-"`
	// PluginSetup is the text of the plugin's "Plugin setup" section: what the
	// plugin runs in sandboxes at each grant. Set exactly when the plugin
	// implements plugin.PluginSetupPlugin.
	PluginSetup func() string `json:"-"`
	// NodesProse is the text of the nodes index: what holds for every node.
	NodesProse func() string `json:"-"`
	// EventsProse is the text of the events index: what holds for every event.
	EventsProse func() string `json:"-"`
}

// Empty reports that nothing is defined.
func (d Definitions) Empty() bool {
	return len(d.Nodes)+len(d.Events)+len(d.Tools)+len(d.Configs)+
		len(d.Proxies)+len(d.Functions)+len(d.Stores) == 0 && d.Prose == nil && d.PluginSetup == nil
}

// ConfigKey is one key of a config struct, reflected by KeysOf.
type ConfigKey struct {
	Path string `json:"path"`
	Type string `json:"type"`
	// Doc is the meaning from the doc tag; defaults and whether the key is
	// required are written in it.
	Doc string `json:"doc"`
}

func isDuration(t reflect.Type) bool { return t == reflect.TypeOf(time.Duration(0)) }

// KeysOf reflects the keys of a config struct from its yaml and doc tags.
// A pointer is its element; a struct nests as parent.child, a slice of
// structs as parent[].child, a map of structs as parent.<name>.child. Every
// field needs a doc tag.
func KeysOf(v any) ([]ConfigKey, error) {
	t := reflect.TypeOf(v)
	if t == nil {
		return nil, fmt.Errorf("KeysOf: nil value")
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return nil, fmt.Errorf("KeysOf: %s is not a struct", t)
	}
	var out []ConfigKey
	if err := reflectKeys(t, "", &out); err != nil {
		return nil, err
	}
	return out, nil
}

func reflectKeys(t reflect.Type, prefix string, out *[]ConfigKey) error {
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		name, opts, _ := strings.Cut(f.Tag.Get("yaml"), ",")
		if name == "-" {
			continue
		}
		if slicesContains(strings.Split(opts, ","), "inline") {
			ft := f.Type
			for ft.Kind() == reflect.Pointer {
				ft = ft.Elem()
			}
			if ft.Kind() != reflect.Struct {
				return fmt.Errorf("%s%s: inline field is not a struct", prefix, f.Name)
			}
			if err := reflectKeys(ft, prefix, out); err != nil {
				return err
			}
			continue
		}
		if name == "" {
			name = strings.ToLower(f.Name)
		}
		path := prefix + name
		doc := f.Tag.Get("doc")
		if doc == "-" {
			// read so that a strict load accepts the key, not documented
			continue
		}
		if doc == "" {
			return fmt.Errorf("config key %s (%s.%s) has no doc tag", path, t, f.Name)
		}
		typ, elem, nest := describe(f.Type)
		*out = append(*out, ConfigKey{Path: path, Type: typ, Doc: doc})
		if elem != nil {
			if err := reflectKeys(elem, path+nest, out); err != nil {
				return err
			}
		}
	}
	return nil
}

func slicesContains(s []string, x string) bool {
	for _, e := range s {
		if e == x {
			return true
		}
	}
	return false
}

// describe returns the type name of t and, for a struct or a slice or map
// of structs, the struct and the separator that leads to its keys.
func describe(t reflect.Type) (name string, elem reflect.Type, nest string) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if isDuration(t) {
		return "duration", nil, ""
	}
	switch t.Kind() {
	case reflect.Struct:
		return "object", t, "."
	case reflect.Slice, reflect.Array:
		e := t.Elem()
		for e.Kind() == reflect.Pointer {
			e = e.Elem()
		}
		if e.Kind() == reflect.Struct {
			return "list of objects", e, "[]."
		}
		return "list of " + scalar(e), nil, ""
	case reflect.Map:
		e := t.Elem()
		for e.Kind() == reflect.Pointer {
			e = e.Elem()
		}
		if e.Kind() == reflect.Struct {
			return "mapping of objects", e, ".<name>."
		}
		return "mapping", nil, ""
	}
	return scalar(t), nil, ""
}

func scalar(t reflect.Type) string {
	if isDuration(t) {
		return "duration"
	}
	switch t.Kind() {
	case reflect.String:
		return "string"
	case reflect.Bool:
		return "bool"
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return "integer"
	case reflect.Float32, reflect.Float64:
		return "number"
	}
	return "any"
}
