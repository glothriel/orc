package js

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/dop251/goja"

	"orc/internal/core"
	"orc/internal/dsl"
	"orc/internal/wftest"
)

// Config wires the workflow test bindings to the caller's loader and node
// types, so `orc validate` and `orc test` know the same types.
type Config struct {
	// Loader loads and validates workflows (required).
	Loader *dsl.Loader
	// Types builds the node types of a workflow run (required).
	Types wftest.TypesFactory
	// Paths are the test paths; workflows are the .yaml and .yml files next
	// to or under them.
	Paths []string
}

// Bindings are the fake, runWorkflow and t.clock bindings of one runtime.
type Bindings struct {
	cfg Config
	rt  *goja.Runtime

	// mu serializes the calls into JavaScript made by the engine's goroutines
	// (fake behaviors) while the test blocks in runWorkflow.
	mu       sync.Mutex
	sessions []*sessionState
	// behaviorErr is the first error a JavaScript behavior threw.
	behaviorErr error

	dirs       []string
	knownTypes map[string]bool
	loaded     map[string][]core.Workflow
}

// NewRuntime creates the runtime of `orc test`: a Runtime with the bindings
// installed; opts may add more hooks, which run after the bindings'.
func NewRuntime(root string, cfg Config, opts Options) (*Runtime, error) {
	if cfg.Loader == nil || cfg.Types == nil {
		return nil, errors.New("workflow test bindings need a loader and a node types factory")
	}
	b := &Bindings{cfg: cfg, loaded: map[string][]core.Workflow{}}
	dirs, err := workflowDirs(cfg.Paths)
	if err != nil {
		return nil, err
	}
	b.dirs = dirs
	o := opts
	o.Globals = func(rt *goja.Runtime) error {
		b.rt = rt
		if err := b.install(); err != nil {
			return err
		}
		if opts.Globals != nil {
			return opts.Globals(rt)
		}
		return nil
	}
	o.BeforeTest = func(rt *goja.Runtime, t *goja.Object) error {
		b.reset()
		if err := t.Set("clock", b.clock()); err != nil {
			return fmt.Errorf("t.clock: %w", err)
		}
		if opts.BeforeTest != nil {
			return opts.BeforeTest(rt, t)
		}
		return nil
	}
	o.AfterTest = func() error {
		err := b.finish()
		if opts.AfterTest != nil {
			if aerr := opts.AfterTest(); aerr != nil && err == nil {
				err = aerr
			}
		}
		return err
	}
	return New(root, o)
}

func (b *Bindings) install() error {
	rt := b.rt
	fakeObj, err := b.fakeObject()
	if err != nil {
		return err
	}
	run := func(call goja.FunctionCall) goja.Value { return b.runWorkflow(call) }
	orc := rt.NewObject()
	for k, v := range map[string]any{"fake": fakeObj, "runWorkflow": run, "test": rt.Get("test"),
		"describe": rt.Get("describe"), "expect": rt.Get("expect")} {
		if err := orc.Set(k, v); err != nil {
			return fmt.Errorf("orc.%s: %w", k, err)
		}
	}
	for _, k := range []string{"fake", "runWorkflow"} {
		if err := rt.Set(k, orc.Get(k)); err != nil {
			return fmt.Errorf("global %s: %w", k, err)
		}
	}
	if err := rt.Set("orc", orc); err != nil {
		return fmt.Errorf("global orc: %w", err)
	}
	return nil
}

// throw raises err as a JavaScript error.
func (b *Bindings) throw(err error) {
	panic(b.rt.NewGoError(err))
}

// reset starts a test: no sessions, no recorded behavior error.
func (b *Bindings) reset() {
	b.sessions = nil
	b.behaviorErr = nil
}

// finish ends a test: it closes the sessions and fails the test when a
// workflow run still stalls and the test never read `stalled`.
func (b *Bindings) finish() error {
	var errs []string
	for _, s := range b.sessions {
		if st, err := s.stalledUnread(); err != nil {
			errs = append(errs, err.Error())
		} else if st != "" {
			errs = append(errs, st)
		}
		_ = s.sess.Close()
	}
	b.sessions = nil
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

// workflowDirs lists the directories with .yaml or .yml files under paths
// (a file stands for its directory).
func workflowDirs(paths []string) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	add := func(dir string) {
		if !seen[dir] {
			seen[dir] = true
			out = append(out, dir)
		}
	}
	for _, p := range paths {
		abs, err := filepath.Abs(p)
		if err != nil {
			return nil, fmt.Errorf("test path %s: %w", p, err)
		}
		info, err := os.Stat(abs)
		if err != nil {
			return nil, fmt.Errorf("test path %s: %w", p, err)
		}
		if !info.IsDir() {
			add(filepath.Dir(abs))
			continue
		}
		err = filepath.WalkDir(abs, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if ext := filepath.Ext(path); !d.IsDir() && (ext == ".yaml" || ext == ".yml") {
				add(filepath.Dir(path))
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("test path %s: %w", p, err)
		}
	}
	sort.Strings(out)
	return out, nil
}

// workflows finds the workflow name among the workflow files, loads and
// validates its directory like `orc validate` and returns the workflows
// there. Problems are an error naming file and line.
func (b *Bindings) workflows(name string) ([]core.Workflow, error) {
	var known []string
	for _, dir := range b.dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", dir, err)
		}
		for _, e := range entries {
			ext := filepath.Ext(e.Name())
			if e.IsDir() || (ext != ".yaml" && ext != ".yml") {
				continue
			}
			base := strings.TrimSuffix(e.Name(), ext)
			known = append(known, base)
			if base != name {
				continue
			}
			if defs, ok := b.loaded[dir]; ok {
				return defs, nil
			}
			defs, probs, err := b.cfg.Loader.LoadDir(dir)
			if err != nil {
				return nil, err
			}
			if len(probs) > 0 {
				lines := make([]string, len(probs))
				for i, p := range probs {
					p.File = filepath.Join(dir, p.File)
					lines[i] = p.String()
				}
				return nil, fmt.Errorf("workflow %q is invalid:\n%s", name, strings.Join(lines, "\n"))
			}
			b.loaded[dir] = defs
			return defs, nil
		}
	}
	sort.Strings(known)
	return nil, fmt.Errorf("unknown workflow %q (known: %s)", name, strings.Join(known, ", "))
}

// toJS converts a Go value to plain JavaScript objects through JSON.
func (b *Bindings) toJS(v any) goja.Value {
	raw, err := json.Marshal(v)
	if err != nil {
		b.throw(fmt.Errorf("convert result: %w", err))
	}
	parse, ok := goja.AssertFunction(b.rt.Get("JSON").ToObject(b.rt).Get("parse"))
	if !ok {
		b.throw(errors.New("JSON.parse is missing"))
	}
	out, err := parse(goja.Undefined(), b.rt.ToValue(string(raw)))
	if err != nil {
		b.throw(err)
	}
	return out
}

// fromJS converts a JavaScript value to Go values through JSON; undefined
// and null are nil.
func (b *Bindings) fromJS(v goja.Value) (any, error) {
	if v == nil || goja.IsUndefined(v) || goja.IsNull(v) {
		return nil, nil
	}
	stringify, ok := goja.AssertFunction(b.rt.Get("JSON").ToObject(b.rt).Get("stringify"))
	if !ok {
		return nil, errors.New("JSON.stringify is missing")
	}
	s, err := stringify(goja.Undefined(), v)
	if err != nil {
		return nil, err
	}
	if goja.IsUndefined(s) {
		return nil, nil
	}
	var out any
	if err := json.Unmarshal([]byte(s.String()), &out); err != nil {
		return nil, fmt.Errorf("convert value: %w", err)
	}
	return out, nil
}

func (b *Bindings) fromJSMap(v goja.Value) (map[string]any, error) {
	x, err := b.fromJS(v)
	if err != nil || x == nil {
		return nil, err
	}
	m, ok := x.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("want an object, got %v", x)
	}
	return m, nil
}

// runWorkflow(name, {input, subject, events, fakes, maxSteps}) starts a
// session, which the test continues with t.clock.advance.
func (b *Bindings) runWorkflow(call goja.FunctionCall) goja.Value {
	name := call.Argument(0).String()
	if goja.IsUndefined(call.Argument(0)) {
		b.throw(errors.New("runWorkflow(name, options): name is missing"))
	}
	defs, err := b.workflows(name)
	if err != nil {
		b.throw(err)
	}
	spec := wftest.Spec{Types: b.cfg.Types, Workflows: defs, Workflow: name}
	if opt, ok := call.Argument(1).(*goja.Object); ok {
		spec.Input, err = b.fromJSMap(opt.Get("input"))
		if err != nil {
			b.throw(fmt.Errorf("runWorkflow %s: input: %w", name, err))
		}
		if v := opt.Get("subject"); v != nil && !goja.IsUndefined(v) {
			spec.Subject = v.String()
		}
		if v := opt.Get("maxSteps"); v != nil && !goja.IsUndefined(v) {
			spec.MaxSteps = int(v.ToInteger())
		}
		spec.Events, err = b.events(opt.Get("events"))
		if err != nil {
			b.throw(fmt.Errorf("runWorkflow %s: events: %w", name, err))
		}
		spec.Fakes, err = b.fakes(opt.Get("fakes"), defs)
		if err != nil {
			b.throw(fmt.Errorf("runWorkflow %s: fakes: %w", name, err))
		}
	}
	sess, err := wftest.Start(context.Background(), spec)
	if err != nil {
		b.throw(fmt.Errorf("runWorkflow %s: %w", name, err))
	}
	st := &sessionState{b: b, sess: sess}
	b.sessions = append(b.sessions, st)
	if err := st.check(); err != nil {
		b.throw(err)
	}
	return st.object()
}

func (b *Bindings) events(v goja.Value) ([]core.Event, error) {
	if v == nil || goja.IsUndefined(v) || goja.IsNull(v) {
		return nil, nil
	}
	return b.eventList(v)
}

func (b *Bindings) eventList(v goja.Value) ([]core.Event, error) {
	x, err := b.fromJS(v)
	if err != nil {
		return nil, err
	}
	raw, _ := json.Marshal(x)
	var evs []core.Event
	if err := json.Unmarshal(raw, &evs); err != nil {
		return nil, fmt.Errorf("want an array of events: %w", err)
	}
	for _, e := range evs {
		if e.Type == "" {
			return nil, errors.New("an event has no type")
		}
	}
	return evs, nil
}

func (b *Bindings) event(v goja.Value) (core.Event, error) {
	x, err := b.fromJS(v)
	if err != nil {
		return core.Event{}, err
	}
	raw, _ := json.Marshal(x)
	var ev core.Event
	if err := json.Unmarshal(raw, &ev); err != nil {
		return ev, fmt.Errorf("want an event object: %w", err)
	}
	if ev.Type == "" {
		return ev, errors.New("an event has no type")
	}
	return ev, nil
}
