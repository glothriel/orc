package script

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/dop251/goja"
)

// ErrModule means a module uses module syntax other than the export
// declarations it supports, or has an export that is not a function or value.
var ErrModule = errors.New("script module is invalid")

// maxIdle is how many idle runtimes a module keeps; the number of
// concurrent calls is not capped.
const maxIdle = 8

// Module is a JavaScript file whose top-level `export const|let|function|
// async function` declarations are readable and callable from Go. It is
// compiled once and runs on a pool of runtimes: a call takes an idle runtime
// or creates one, and returns it afterwards, so calls never wait for each
// other. Top-level code runs once per runtime, so a module must be
// stateless. It is safe for concurrent use.
type Module struct {
	label   string
	prog    *goja.Program
	exports map[string]struct{}

	mu   sync.Mutex
	idle []*instance
	byRT map[*goja.Runtime]*instance
}

// instance is one runtime of a module.
type instance struct {
	rt  *goja.Runtime
	clk *clock // the clock of the call in progress; set only while it runs

	// thaw parses JSON text into a deeply frozen value; it holds the
	// runtime's own JSON.parse and Object.freeze from before the module ran.
	thaw goja.Callable
}

// readOnly marks an argument of a call: the function gets a deeply frozen
// JavaScript copy of the value.
type readOnly struct{ v any }

// ReadOnly wraps v as a call argument for Call, CallPath, CallExpr and
// CallNested. The function receives a copy made for that call from plain
// JavaScript objects (through JSON), deeply frozen, so a write to it at any
// depth throws a TypeError and no call can reach another one's value. A value
// that does not marshal to JSON makes the call return an error.
func ReadOnly(v any) any { return readOnly{v: v} }

// ArgFunc is a call argument that is built on the runtime of the call, after
// bind: CallPath, CallNested and CallExpr pass what it returns. An error
// makes the call return it, wrapped.
type ArgFunc func(rt *goja.Runtime) (any, error)

const thawSrc = `(function () {
	const parse = JSON.parse, freeze = Object.freeze;
	const deep = (v) => {
		if (v !== null && typeof v === "object") {
			for (const k of Object.keys(v)) deep(v[k]);
			freeze(v);
		}
		return v;
	};
	return (text) => deep(parse(text));
})()`

// LoadModule runs source once (top level code included) under Deny and
// collects its exports. label names the module in errors. Any other
// export form and every import is an ErrModule naming the line.
func LoadModule(label, source string) (*Module, error) {
	body, names, err := stripExports(source)
	if err != nil {
		return nil, fmt.Errorf("%s: %w: %w", label, ErrModule, err)
	}
	// "use strict" stays on the first line so line numbers are the file's.
	prg, err := goja.Compile(label, `"use strict";`+body, false)
	if err != nil {
		return nil, fmt.Errorf("%s: %w: %w", label, ErrCompile, err)
	}
	m := &Module{label: label, prog: prg, exports: map[string]struct{}{}, byRT: map[*goja.Runtime]*instance{}}
	in, err := m.newInstance()
	if err != nil {
		return nil, err
	}
	m.release(in)
	for _, n := range names {
		m.exports[n] = struct{}{}
	}
	return m, nil
}

// newInstance creates a runtime and runs the top level code on it.
func (m *Module) newInstance() (*instance, error) {
	rt := goja.New()
	if err := Deny(rt); err != nil {
		return nil, fmt.Errorf("%s: %w", m.label, err)
	}
	if err := rt.Set("btoa", btoa()); err != nil {
		return nil, fmt.Errorf("%s: %w", m.label, err)
	}
	in := &instance{rt: rt}
	tv, err := rt.RunString(thawSrc)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", m.label, err)
	}
	in.thaw, _ = goja.AssertFunction(tv)
	clk := newClock(rt, time.Second)
	in.clk = clk
	_, err = rt.RunProgram(m.prog)
	clk.finish()
	in.clk = nil
	rt.ClearInterrupt()
	if err != nil {
		return nil, m.mapError(err)
	}
	m.mu.Lock()
	m.byRT[rt] = in
	m.mu.Unlock()
	return in, nil
}

func (m *Module) acquire() (*instance, error) {
	m.mu.Lock()
	if n := len(m.idle); n > 0 {
		in := m.idle[n-1]
		m.idle = m.idle[:n-1]
		m.mu.Unlock()
		return in, nil
	}
	m.mu.Unlock()
	return m.newInstance()
}

func (m *Module) release(in *instance) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.idle) < maxIdle {
		m.idle = append(m.idle, in)
		return
	}
	delete(m.byRT, in.rt)
}

// Owns reports whether rt is a runtime of the module.
func (m *Module) Owns(rt *goja.Runtime) bool { return rt != nil && m.instanceOf(rt) != nil }

// instanceOf is the instance of a runtime a call of the module runs on.
func (m *Module) instanceOf(rt *goja.Runtime) *instance {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.byRT[rt]
}

// Has reports whether the module exports name.
func (m *Module) Has(name string) bool {
	_, ok := m.exports[name]
	return ok
}

// Names returns the exported names.
func (m *Module) Names() []string {
	out := make([]string, 0, len(m.exports))
	for n := range m.exports {
		out = append(out, n)
	}
	return out
}

// Value returns the export name exported to Go values (a function exports
// as a Go func and is better called with Call). It is nil for an unknown
// name.
func (m *Module) Value(name string) any {
	if !m.Has(name) {
		return nil
	}
	in, err := m.acquire()
	if err != nil {
		return nil
	}
	defer m.release(in)
	v, err := in.rt.RunString(name)
	if err != nil || v == nil || goja.IsUndefined(v) || goja.IsNull(v) {
		return nil
	}
	return v.Export()
}

// Call calls the exported function name with args. bind sets host functions
// and values on the runtime (rt.Set) for this call. An async function is
// awaited to its value or error. The timeout counts JavaScript execution
// only, not time in functions wrapped by Helper.
func (m *Module) Call(ctx context.Context, timeout time.Duration, name string, bind func(rt *goja.Runtime) error, args ...any) (any, error) {
	return m.CallPath(ctx, timeout, name, nil, bind, args...)
}

// CallPath is Call for a function that is a member of an exported object:
// export.path[0].path[1]..., called with the object it is a member of as
// this.
func (m *Module) CallPath(ctx context.Context, timeout time.Duration, name string, path []string, bind func(rt *goja.Runtime) error, args ...any) (any, error) {
	if !m.Has(name) {
		return nil, fmt.Errorf("%s: no export %q", m.label, name)
	}
	return m.invoke(ctx, timeout, name, path, bind, args)
}

// CallExpr evaluates expr, a JavaScript expression of a function that may
// use the exports of the module (a wrapper that reaches into an exported
// object), and calls it like Call. The host builds expr; scripts never do.
func (m *Module) CallExpr(ctx context.Context, timeout time.Duration, expr string, bind func(rt *goja.Runtime) error, args ...any) (any, error) {
	return m.invoke(ctx, timeout, expr, nil, bind, args)
}

// CallNested is CallPath for a call made from a host function that a script
// of this module called (inside a Helper), on the runtime rt of that call: a
// proxy's prepare that a node's fetch needs. It runs the function
// synchronously on that runtime (a promise it returns is an error) and
// counts its time against the timeout of the outer call.
func (m *Module) CallNested(rt *goja.Runtime, name string, path []string, bind func(rt *goja.Runtime) error, args ...any) (any, error) {
	if !m.Has(name) {
		return nil, fmt.Errorf("%s: no export %q", m.label, name)
	}
	in := m.instanceOf(rt)
	if in == nil {
		return nil, fmt.Errorf("%s: nested call outside a call of the module", m.label)
	}
	if bind != nil {
		if err := bind(rt); err != nil {
			return nil, fmt.Errorf("%s: bind: %w", m.label, err)
		}
	}
	if clk := in.clk; clk != nil {
		clk.resume()
		defer clk.pause()
	}
	v, err := m.callFn(rt, name, path, args)
	if err != nil {
		return nil, err
	}
	if v == nil || goja.IsUndefined(v) || goja.IsNull(v) {
		return nil, nil
	}
	if _, ok := v.Export().(*goja.Promise); ok {
		return nil, fmt.Errorf("%s: %q returned a promise, which a nested call cannot await", m.label, name)
	}
	return v.Export(), nil
}

// callFn evaluates name, follows path and calls the function there.
func (m *Module) callFn(rt *goja.Runtime, name string, path []string, args []any) (goja.Value, error) {
	fv, err := rt.RunString(name)
	if err != nil {
		return nil, m.mapError(err)
	}
	this := goja.Undefined()
	label := name
	for _, key := range path {
		obj, ok := fv.(*goja.Object)
		if !ok {
			return nil, fmt.Errorf("%s: %q is not an object", m.label, label)
		}
		this, fv = obj, obj.Get(key)
		label += "." + key
		if fv == nil {
			return nil, fmt.Errorf("%s: %q is not a function", m.label, label)
		}
	}
	fn, ok := goja.AssertFunction(fv)
	if !ok {
		return nil, fmt.Errorf("%s: %q is not a function", m.label, label)
	}
	gargs := make([]goja.Value, len(args))
	for i, a := range args {
		if af, ok := a.(ArgFunc); ok {
			v, err := af(rt)
			if err != nil {
				return nil, fmt.Errorf("%s: argument %d: %w", m.label, i, err)
			}
			a = v
		}
		ro, ok := a.(readOnly)
		if !ok {
			gargs[i] = rt.ToValue(a)
			continue
		}
		fv, err := m.freeze(rt, ro.v)
		if err != nil {
			return nil, fmt.Errorf("%s: read-only argument %d: %w", m.label, i, err)
		}
		gargs[i] = fv
	}
	v, err := fn(this, gargs...)
	if err != nil {
		return nil, m.mapError(err)
	}
	return v, nil
}

// freeze turns v into a deeply frozen JavaScript value on rt.
func (m *Module) freeze(rt *goja.Runtime, v any) (goja.Value, error) {
	in := m.instanceOf(rt)
	if in == nil || in.thaw == nil {
		return nil, errors.New("no runtime of the module")
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("marshal: %w", err)
	}
	out, err := in.thaw(goja.Undefined(), rt.ToValue(string(b)))
	if err != nil {
		return nil, m.mapError(err)
	}
	return out, nil
}

func (m *Module) invoke(ctx context.Context, timeout time.Duration, name string, path []string, bind func(rt *goja.Runtime) error, args []any) (any, error) {
	in, err := m.acquire()
	if err != nil {
		return nil, err
	}
	defer m.release(in)
	rt := in.rt
	if bind != nil {
		if err := bind(rt); err != nil {
			return nil, fmt.Errorf("%s: bind: %w", m.label, err)
		}
	}
	clk := newClock(rt, timeout)
	in.clk = clk
	stop := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			clk.interrupt(ctx.Err())
		case <-stop:
		}
	}()
	v, err := m.callFn(rt, name, path, args)
	if err == nil {
		if v, err = m.settle(v); err != nil {
			err = m.mapError(err)
		}
	}
	close(stop)
	clk.finish()
	in.clk = nil
	rt.ClearInterrupt()
	if err != nil {
		return nil, err
	}
	if v == nil || goja.IsUndefined(v) || goja.IsNull(v) {
		return nil, nil
	}
	return v.Export(), nil
}

// settle returns the value a promise resolved to, or its rejection as an
// error. The job queue has run when the call returned; a promise still
// pending then can never settle.
func (m *Module) settle(v goja.Value) (goja.Value, error) {
	obj, ok := v.(*goja.Object)
	if !ok {
		return v, nil
	}
	p, ok := obj.Export().(*goja.Promise)
	if !ok {
		return v, nil
	}
	switch p.State() {
	case goja.PromiseStateFulfilled:
		return p.Result(), nil
	case goja.PromiseStateRejected:
		return nil, fmt.Errorf("promise rejected: %s", p.Result().String())
	}
	return nil, errPending
}

var errPending = errors.New("async export never settled")

// Helper wraps a Go function that a script running on the runtime rt calls,
// so that its time does not count against the timeout (see Script.Helper).
// rt is read when the function is called, so a binding can build the helper
// before the runtime is known.
func (m *Module) Helper(rt func() *goja.Runtime, fn func(call goja.FunctionCall) goja.Value) func(call goja.FunctionCall) goja.Value {
	return func(call goja.FunctionCall) goja.Value {
		var clk *clock
		if in := m.instanceOf(rt()); in != nil {
			clk = in.clk
		}
		if clk == nil {
			return fn(call)
		}
		clk.pause()
		defer clk.resume()
		return fn(call)
	}
}

func (m *Module) mapError(err error) error {
	var interrupted *goja.InterruptedError
	if errors.As(err, &interrupted) {
		if cause, ok := interrupted.Value().(error); ok && !errors.Is(cause, errTimer) {
			return fmt.Errorf("%s: interrupted: %w", m.label, cause)
		}
		return fmt.Errorf("%s: %w", m.label, ErrTimeout)
	}
	return fmt.Errorf("%s: %w: %w", m.label, ErrThrown, err)
}

// stripExports blanks the `export` keyword of supported top-level
// declarations (keeping every offset and line) and returns the exported names.
func stripExports(src string) (string, []string, error) {
	b := []byte(src)
	var names []string
	line := 1
	depth := 0
	var tmpl []int // brace depth at each open `${` of a template
	i := 0
	n := len(b)
	for i < n {
		c := b[i]
		switch {
		case c == '\n':
			line++
			i++
		case c == '/' && i+1 < n && b[i+1] == '/':
			for i < n && b[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < n && b[i+1] == '*':
			i += 2
			for i < n && (b[i] != '*' || i+1 >= n || b[i+1] != '/') {
				if b[i] == '\n' {
					line++
				}
				i++
			}
			i += 2
		case c == '"' || c == '\'':
			i++
			for i < n && b[i] != c && b[i] != '\n' {
				if b[i] == '\\' {
					i++
				}
				i++
			}
			i++
		case c == '`':
			i = skipTemplate(b, i+1, &line, &tmpl, depth)
		case c == '{' || c == '(' || c == '[':
			depth++
			i++
		case c == '}' && len(tmpl) > 0 && tmpl[len(tmpl)-1] == depth:
			tmpl = tmpl[:len(tmpl)-1]
			i = skipTemplate(b, i+1, &line, &tmpl, depth)
		case c == '}' || c == ')' || c == ']':
			depth--
			i++
		case isIdentStart(c):
			j := i
			for j < n && isIdentPart(b[j]) {
				j++
			}
			word := string(b[i:j])
			prop := i > 0 && prevSignificant(b, i) == '.'
			if depth == 0 && !prop && (word == "export" || word == "import") {
				if word == "import" {
					return "", nil, fmt.Errorf("line %d: import is not supported", line)
				}
				name, _, err := exportDecl(b, j)
				if err != nil {
					return "", nil, fmt.Errorf("line %d: %w", line, err)
				}
				names = append(names, name)
				for k := i; k < j; k++ {
					b[k] = ' '
				}
			}
			i = j
		default:
			i++
		}
	}
	return string(b), names, nil
}

// skipTemplate scans a template literal body from i; it returns at the
// closing backtick or at a `${`, which it records on tmpl.
func skipTemplate(b []byte, i int, line *int, tmpl *[]int, depth int) int {
	for i < len(b) {
		switch {
		case b[i] == '\\':
			i += 2
			continue
		case b[i] == '\n':
			*line++
		case b[i] == '`':
			return i + 1
		case b[i] == '$' && i+1 < len(b) && b[i+1] == '{':
			*tmpl = append(*tmpl, depth)
			return i + 2
		}
		i++
	}
	return i
}

func prevSignificant(b []byte, i int) byte {
	for i--; i >= 0; i-- {
		if b[i] != ' ' && b[i] != '\t' {
			return b[i]
		}
	}
	return 0
}

// exportDecl reads what follows `export` and returns the declared name.
func exportDecl(b []byte, i int) (string, int, error) {
	word := func() string {
		for i < len(b) && (b[i] == ' ' || b[i] == '\t' || b[i] == '\n' || b[i] == '\r') {
			i++
		}
		j := i
		for j < len(b) && isIdentPart(b[j]) {
			j++
		}
		w := string(b[i:j])
		i = j
		return w
	}
	kw := word()
	switch kw {
	case "async":
		if word() != "function" {
			return "", 0, errors.New("unsupported export form")
		}
		return exportName(b, i, false)
	case "function":
		return exportName(b, i, true)
	case "const", "let":
		return exportName(b, i, false)
	}
	return "", 0, fmt.Errorf("unsupported export form %q: use export const, let, function or async function", strings.TrimSpace(kw))
}

func exportName(b []byte, i int, star bool) (string, int, error) {
	for i < len(b) && (b[i] == ' ' || b[i] == '\t' || b[i] == '\n' || b[i] == '\r' || (star && b[i] == '*')) {
		if star && b[i] == '*' {
			return "", 0, errors.New("generator exports are not supported")
		}
		i++
	}
	j := i
	for j < len(b) && isIdentPart(b[j]) {
		j++
	}
	if j == i || !isIdentStart(b[i]) {
		return "", 0, errors.New("unsupported export form: a declaration needs a plain name")
	}
	return string(b[i:j]), j, nil
}

func isIdentStart(c byte) bool {
	return c == '_' || c == '$' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c >= 0x80
}

func isIdentPart(c byte) bool { return isIdentStart(c) || (c >= '0' && c <= '9') }
