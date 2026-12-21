// Package dsl parses workflows (YAML) into core.Workflow and
// validates them statically.
package dsl

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"orc/internal/core"
)

// Loader loads and validates workflows from a workflows directory.
type Loader struct {
	types       core.Lookup[core.NodeType]
	analyzer    core.ExprAnalyzer
	unknownHint func(nodeType string) string
	eventTypes  map[string]bool
	checks      Checks
}

// NewLoader returns a loader validating node types against types and
// expressions with analyzer.
func NewLoader(types core.Lookup[core.NodeType], analyzer core.ExprAnalyzer) *Loader {
	return &Loader{types: types, analyzer: analyzer}
}

// WithUnknownTypeHint returns the loader with hint, which explains an
// unknown node type (for example, that the plugin owning it is not
// configured); an empty result adds nothing.
func (l *Loader) WithUnknownTypeHint(hint func(nodeType string) string) *Loader {
	l.unknownHint = hint
	return l
}

// WithEventTypes returns the loader rejecting an event type outside types
// (and the core events chat.feedback and async.finished) in trigger.on, interrupt and wait
// events. Without it the check is skipped.
func (l *Loader) WithEventTypes(types []string) *Loader {
	l.eventTypes = map[string]bool{core.ChatFeedbackEvent: true, core.EventAsyncFinished: true}
	for _, t := range types {
		l.eventTypes[t] = true
	}
	return l
}

// Checks are the checks that need the configuration of the control plane.
// A nil function checks nothing.
type Checks struct {
	// Access returns why the settings of the proxy named in sandbox.access
	// are wrong, nil when they are fine. Settings holding a template are not
	// passed: they are checked when the job is rendered.
	Access func(proxy string, settings map[string]any) error
	// Capability returns why the capability name granted by an agent node
	// is wrong, nil when it is fine.
	Capability func(name string) error
}

// WithChecks returns the loader running checks on sandbox.access and on the
// capabilities of agent nodes.
func (l *Loader) WithChecks(c Checks) *Loader {
	l.checks = c
	return l
}

// checkEventType reports an event type no plugin declares.
func (v *validator) checkEventType(line int, where, typ string) {
	if v.l.eventTypes == nil || typ == "" || v.l.eventTypes[typ] {
		return
	}
	v.add(line, "%s: unknown event type %q", where, typ)
}

// dirContext is the shared content of a workflows directory.
type dirContext struct {
	dir      string
	files    map[string]string
	defFiles []string
	defNames map[string]bool
	// imageNames holds the workflows that set sandbox.image.
	imageNames map[string]bool
	problems   []core.Problem
}

// LoadDir loads and validates every workflow in dir. Workflows with
// problems are not returned.
func (l *Loader) LoadDir(dir string) ([]core.Workflow, []core.Problem, error) {
	dc, err := l.loadContext(dir)
	if err != nil {
		return nil, nil, err
	}
	probs := append([]core.Problem(nil), dc.problems...)
	var defs []core.Workflow
	for _, f := range dc.defFiles {
		def, p, err := l.loadWorkflow(dc, f)
		if err != nil {
			return nil, nil, err
		}
		probs = append(probs, p...)
		if len(p) == 0 && len(dc.problems) == 0 {
			defs = append(defs, def)
		}
	}
	return defs, probs, nil
}

// LoadFile loads and validates one workflow file. Other workflows in
// the same directory are known by name (map.run).
func (l *Loader) LoadFile(path string) (core.Workflow, []core.Problem, error) {
	dc, err := l.loadContext(filepath.Dir(path))
	if err != nil {
		return core.Workflow{}, nil, err
	}
	def, probs, err := l.loadWorkflow(dc, filepath.Base(path))
	if err != nil {
		return core.Workflow{}, nil, err
	}
	return def, append(append([]core.Problem(nil), dc.problems...), probs...), nil
}

func (l *Loader) loadContext(dir string) (*dirContext, error) {
	dc := &dirContext{dir: dir, files: map[string]string{}, defNames: map[string]bool{}, imageNames: map[string]bool{}}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read workflows dir: %w", err)
	}
	for _, e := range entries {
		name := e.Name()
		ext := filepath.Ext(name)
		if e.IsDir() || (ext != ".yaml" && ext != ".yml") {
			continue
		}
		dc.defFiles = append(dc.defFiles, name)
		def := strings.TrimSuffix(name, ext)
		dc.defNames[def] = true
		if src, err := os.ReadFile(filepath.Join(dir, name)); err == nil {
			if root, err := parseYAML(src); err == nil && namesImage(root) {
				dc.imageNames[def] = true
			}
		}
	}
	for _, sub := range []string{"prompts", "schemas", "lib"} {
		if err := dc.readTree(sub); err != nil {
			return nil, err
		}
	}
	dc.checkContent(l.analyzer)
	return dc, nil
}

func (dc *dirContext) readTree(sub string) error {
	root := filepath.Join(dc.dir, sub)
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("read: %w", err)
		}
		rel, err := filepath.Rel(dc.dir, path)
		if err != nil {
			return fmt.Errorf("relative path: %w", err)
		}
		dc.files[filepath.ToSlash(rel)] = string(b)
		return nil
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("read %s: %w", sub, err)
	}
	return nil
}

// checkContent compiles the JS library and the JSON schemas.
func (dc *dirContext) checkContent(analyzer core.ExprAnalyzer) {
	for _, name := range sortedKeys(dc.files) {
		src := dc.files[name]
		switch {
		case strings.HasPrefix(name, "lib/"):
			if err := analyzer.CheckLibrary(src); err != nil {
				dc.problems = append(dc.problems, core.Problem{File: name, Line: 1, Message: err.Error()})
			}
		case strings.HasPrefix(name, "schemas/"):
			if err := compileSchema(name, []byte(src)); err != nil {
				dc.problems = append(dc.problems, core.Problem{File: name, Line: 1, Message: err.Error()})
			}
		}
	}
}

func compileSchema(name string, src []byte) error {
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(src))
	if err != nil {
		return fmt.Errorf("schema %s: %w", name, err)
	}
	c := jsonschema.NewCompiler()
	url := "mem:///" + name
	if err := c.AddResource(url, doc); err != nil {
		return fmt.Errorf("schema %s: %w", name, err)
	}
	if _, err := c.Compile(url); err != nil {
		return fmt.Errorf("schema %s: %w", name, err)
	}
	return nil
}

func (l *Loader) loadWorkflow(dc *dirContext, file string) (core.Workflow, []core.Problem, error) {
	src, err := os.ReadFile(filepath.Join(dc.dir, file))
	if err != nil {
		return core.Workflow{}, nil, fmt.Errorf("read workflow: %w", err)
	}
	root, err := parseYAML(src)
	if err != nil {
		return core.Workflow{}, []core.Problem{yamlProblem(file, err)}, nil
	}
	v := &validator{l: l, dc: dc, file: file}
	def := v.build(root)
	def.Files = dc.files
	def.Hash = hashWorkflow(src, dc)
	v.validate(&def)
	sort.SliceStable(v.probs, func(i, j int) bool { return v.probs[i].Line < v.probs[j].Line })
	return def, v.probs, nil
}

func yamlProblem(file string, err error) core.Problem {
	var yerr *yamlError
	if errors.As(err, &yerr) {
		return core.Problem{File: file, Line: yerr.line, Message: yerr.msg}
	}
	return core.Problem{File: file, Line: 1, Message: err.Error()}
}

// hashWorkflow hashes the workflow source and every file it may use.
func hashWorkflow(src []byte, dc *dirContext) string {
	h := sha256.New()
	write := func(parts ...string) {
		for _, p := range parts {
			h.Write([]byte(p))
			h.Write([]byte{0})
		}
	}
	write("workflow", string(src))
	for _, name := range sortedKeys(dc.files) {
		write(name, dc.files[name])
	}
	return hex.EncodeToString(h.Sum(nil))
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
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

// namesImage reports whether a workflow sets sandbox.image at the top level
// or in any node.
func namesImage(root *ynode) bool {
	has := func(n *ynode) bool {
		sb, ok := n.get("sandbox")
		if !ok || !sb.isMap {
			return false
		}
		_, ok = sb.get("image")
		return ok
	}
	if has(root) {
		return true
	}
	nodes, ok := root.get("nodes")
	if !ok {
		return false
	}
	for _, p := range nodes.pairs {
		if p.val.isMap && has(p.val) {
			return true
		}
	}
	return false
}
