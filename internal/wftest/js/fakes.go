package js

import (
	"errors"
	"fmt"

	"github.com/dop251/goja"

	"orc/internal/core"
	"orc/internal/wftest"
)

// fakeMark is the property that tells the objects fake.* returns from other
// objects.
const fakeMark = "__orcFake"

// fakeObject is the global `fake`: each function returns a descriptor that
// runWorkflow reads in its `fakes` (arrays nest).
func (b *Bindings) fakeObject() (*goja.Object, error) {
	rt := b.rt
	o := rt.NewObject()
	desc := func(kind string, fields map[string]any) goja.Value {
		d := rt.NewObject()
		_ = d.Set(fakeMark, kind)
		for k, v := range fields {
			_ = d.Set(k, v)
		}
		return d
	}
	need := func(fn string, call goja.FunctionCall, n int) {
		if len(call.Arguments) < n || goja.IsUndefined(call.Argument(n-1)) {
			b.throw(fmt.Errorf("%s: missing argument %d", fn, n))
		}
	}
	funcs := map[string]func(goja.FunctionCall) goja.Value{
		"node": func(c goja.FunctionCall) goja.Value {
			need("fake.node(id, behavior)", c, 2)
			return desc("node", map[string]any{"name": c.Argument(0).String(), "behavior": c.Argument(1)})
		},
		"type": func(c goja.FunctionCall) goja.Value {
			need("fake.type(type, behavior)", c, 2)
			return desc("type", map[string]any{"name": c.Argument(0).String(), "behavior": c.Argument(1)})
		},
		"job": func(c goja.FunctionCall) goja.Value {
			need("fake.job(nodeOrType, behavior)", c, 2)
			return desc("job", map[string]any{"name": c.Argument(0).String(), "behavior": c.Argument(1)})
		},
		"sequence": func(c goja.FunctionCall) goja.Value {
			return desc("sequence", map[string]any{"entries": rt.NewArray(sliceOf(c.Arguments)...)})
		},
		"fail": func(c goja.FunctionCall) goja.Value {
			need("fake.fail(message)", c, 1)
			return desc("fail", map[string]any{"message": c.Argument(0).String()})
		},
		"emit": func(c goja.FunctionCall) goja.Value {
			need("fake.emit(event, {after | whenWaiting})", c, 2)
			return desc("emit", map[string]any{"event": c.Argument(0), "when": c.Argument(1)})
		},
	}
	for k, f := range funcs {
		if err := o.Set(k, f); err != nil {
			return nil, fmt.Errorf("fake.%s: %w", k, err)
		}
	}
	return o, nil
}

func sliceOf(vs []goja.Value) []any {
	out := make([]any, len(vs))
	for i, v := range vs {
		out[i] = v
	}
	return out
}

func (b *Bindings) kind(v goja.Value) string {
	o, ok := v.(*goja.Object)
	if !ok {
		return ""
	}
	if k := o.Get(fakeMark); k != nil && !goja.IsUndefined(k) {
		return k.String()
	}
	return ""
}

// fakes reads the `fakes` option: fake.* descriptors in arrays of any depth.
// defs say whether the name of fake.job is a node or a node type.
func (b *Bindings) fakes(v goja.Value, defs []core.Workflow) ([]wftest.Fake, error) {
	if v == nil || goja.IsUndefined(v) || goja.IsNull(v) {
		return nil, nil
	}
	nodes := map[string]bool{}
	for _, w := range defs {
		for _, n := range w.Nodes {
			nodes[n.ID] = true
		}
	}
	var out []wftest.Fake
	var walk func(v goja.Value, path string) error
	walk = func(v goja.Value, path string) error {
		o, ok := v.(*goja.Object)
		if !ok {
			return fmt.Errorf("%s: not a fake (use fake.node, fake.type, fake.job or fake.emit)", path)
		}
		if o.ClassName() == "Array" {
			n := int(o.Get("length").ToInteger())
			for i := 0; i < n; i++ {
				if err := walk(o.Get(fmt.Sprint(i)), fmt.Sprintf("%s[%d]", path, i)); err != nil {
					return err
				}
			}
			return nil
		}
		name := ""
		if n := o.Get("name"); n != nil && !goja.IsUndefined(n) {
			name = n.String()
		}
		switch b.kind(o) {
		case "node":
			out = append(out, wftest.NodeFake{Node: name, Behavior: b.nodeBehavior(o.Get("behavior"))})
		case "type":
			out = append(out, wftest.NodeFake{Type: name, Behavior: b.nodeBehavior(o.Get("behavior"))})
		case "job":
			beh := b.jobBehavior(o.Get("behavior"))
			if nodes[name] {
				out = append(out, wftest.JobFake{Node: name, Behavior: beh})
			}
			// A node id that is also a type name fakes the type too.
			if b.typeKnown(name) || !nodes[name] {
				out = append(out, wftest.JobFake{Type: name, Behavior: beh})
			}
		case "emit":
			ev, err := b.event(o.Get("event"))
			if err != nil {
				return fmt.Errorf("%s: fake.emit: %w", path, err)
			}
			when, ok := o.Get("when").(*goja.Object)
			if !ok {
				return fmt.Errorf("%s: fake.emit needs {after: \"<node>#<n>\"} or {whenWaiting: \"<node>#<n>\"}", path)
			}
			rule := wftest.EmitRule{Event: ev}
			if a := when.Get("after"); a != nil && !goja.IsUndefined(a) {
				rule.After = a.String()
			}
			if w := when.Get("whenWaiting"); w != nil && !goja.IsUndefined(w) {
				rule.WhenWaiting = w.String()
			}
			if (rule.After == "") == (rule.WhenWaiting == "") {
				return fmt.Errorf("%s: fake.emit needs exactly one of after and whenWaiting", path)
			}
			out = append(out, rule)
		case "":
			return fmt.Errorf("%s: not a fake (use fake.node, fake.type, fake.job or fake.emit)", path)
		default:
			return fmt.Errorf("%s: fake.%s cannot stand in fakes; give it to fake.node, fake.type or fake.job", path, b.kind(o))
		}
		return nil
	}
	if err := walk(v, "fakes"); err != nil {
		return nil, err
	}
	return out, nil
}

// typeKnown reports whether name is a node type of the node types factory.
func (b *Bindings) typeKnown(name string) bool {
	if b.knownTypes == nil {
		b.knownTypes = map[string]bool{}
		if types, err := b.cfg.Types(nil, nil); err == nil {
			for _, n := range types.Names() {
				b.knownTypes[n] = true
			}
		}
	}
	return b.knownTypes[name]
}

// behaviorFailed records the first error a behavior threw; runWorkflow
// throws it after the engine is idle.
func (b *Bindings) behaviorFailed(err error) {
	if b.behaviorErr == nil {
		b.behaviorErr = err
	}
}

// resolve reduces a behavior value for the node run number to a literal
// object or a fail descriptor: functions are called with call, sequences
// pick their entry by number.
func (b *Bindings) resolve(v goja.Value, number int, call func() goja.Value) (*goja.Object, error) {
	for depth := 0; depth < 8; depth++ {
		if v == nil || goja.IsUndefined(v) || goja.IsNull(v) {
			return nil, nil
		}
		if fn, ok := goja.AssertFunction(v); ok {
			var err error
			if v, err = fn(goja.Undefined(), call()); err != nil {
				return nil, err
			}
			continue
		}
		o, ok := v.(*goja.Object)
		if !ok {
			return nil, fmt.Errorf("a fake behavior is an object, a function or fake.sequence, got %v", v)
		}
		if b.kind(o) == "sequence" {
			entries, _ := o.Get("entries").(*goja.Object)
			n := int(entries.Get("length").ToInteger())
			if n == 0 {
				return nil, nil
			}
			v = entries.Get(fmt.Sprint(min(number, n) - 1))
			continue
		}
		return o, nil
	}
	return nil, errors.New("a fake behavior nests too deep")
}

func (b *Bindings) failMessage(o *goja.Object) (string, bool) {
	if o != nil && b.kind(o) == "fail" {
		return o.Get("message").String(), true
	}
	return "", false
}

func (b *Bindings) nodeBehavior(v goja.Value) wftest.NodeBehavior {
	return func(c wftest.Call) wftest.NodeResult {
		b.mu.Lock()
		defer b.mu.Unlock()
		res, err := b.nodeResult(v, c)
		if err != nil {
			err = fmt.Errorf("fake for node %s (run #%d): %w", c.Node, c.Number, err)
			b.behaviorFailed(err)
			return wftest.NodeResult{Fail: err.Error()}
		}
		return res
	}
}

func (b *Bindings) nodeResult(v goja.Value, c wftest.Call) (wftest.NodeResult, error) {
	o, err := b.resolve(v, c.Number, func() goja.Value {
		return b.toJS(map[string]any{"node": c.Node, "number": c.Number, "type": c.Type, "params": c.Params,
			"input": c.Input, "vars": c.Vars, "outputs": c.Outputs})
	})
	if err != nil || o == nil {
		return wftest.NodeResult{}, err
	}
	if msg, ok := b.failMessage(o); ok {
		return wftest.NodeResult{Fail: msg}, nil
	}
	var res wftest.NodeResult
	if p := o.Get("port"); p != nil && !goja.IsUndefined(p) {
		res.Port = p.String()
	}
	if res.Output, err = b.fromJSMap(o.Get("output")); err != nil {
		return res, fmt.Errorf("output: %w", err)
	}
	if res.Vars, err = b.fromJSMap(o.Get("vars")); err != nil {
		return res, fmt.Errorf("vars: %w", err)
	}
	if em := o.Get("emit"); em != nil && !goja.IsUndefined(em) {
		if res.Emit, err = b.eventList(em); err != nil {
			return res, fmt.Errorf("emit: %w", err)
		}
	}
	return res, nil
}

func (b *Bindings) jobBehavior(v goja.Value) wftest.JobBehavior {
	return func(c wftest.Call) wftest.JobResult {
		b.mu.Lock()
		defer b.mu.Unlock()
		res, err := b.jobResult(v, c)
		if err != nil {
			err = fmt.Errorf("job fake for node %s (run #%d): %w", c.Node, c.Number, err)
			b.behaviorFailed(err)
			return wftest.JobResult{Status: core.JobFailed, Error: err.Error()}
		}
		return res
	}
}

func (b *Bindings) jobResult(v goja.Value, c wftest.Call) (wftest.JobResult, error) {
	o, err := b.resolve(v, c.Number, func() goja.Value {
		return b.toJS(map[string]any{"kind": c.Kind, "params": c.Params, "node": c.Node, "number": c.Number})
	})
	if err != nil || o == nil {
		return wftest.JobResult{}, err
	}
	if msg, ok := b.failMessage(o); ok {
		return wftest.JobResult{Status: core.JobFailed, Error: msg}, nil
	}
	var res wftest.JobResult
	if p := o.Get("port"); p != nil && !goja.IsUndefined(p) {
		res.Port = p.String()
	}
	if s := o.Get("status"); s != nil && !goja.IsUndefined(s) {
		res.Status = core.JobStatus(s.String())
	}
	if e := o.Get("error"); e != nil && !goja.IsUndefined(e) {
		res.Error = e.String()
	}
	if res.Output, err = b.fromJSMap(o.Get("output")); err != nil {
		return res, fmt.Errorf("output: %w", err)
	}
	return res, nil
}
