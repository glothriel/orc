// Package expr implements core.Evaluator and core.ExprAnalyzer on goja:
// {{...}} templates, scripts and the JS library of a definition. Every
// evaluation runs in a fresh goja.Runtime with an interrupt timeout and
// without Date.now, Math.random and eval.
package expr

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"sync"
	"time"

	"github.com/dop251/goja"

	"orc/internal/core"
)

// DefaultTimeout is the evaluation interrupt timeout.
const DefaultTimeout = 2 * time.Second

const prelude = `(function (g) {
  var deny = function (name) {
    return function () { throw new Error(name + " is not allowed in expressions"); };
  };
  Date.now = deny("Date.now");
  Math.random = deny("Math.random");
  g.eval = deny("eval");
  g.__json = function (v) { return v === undefined ? undefined : JSON.stringify(v); };
  g.__str = function (v) { return (typeof v === "object" && v !== null) ? JSON.stringify(v) : String(v); };
  g.unique = function (list) {
    var seen = {}, out = [];
    for (var i = 0; i < list.length; i++) {
      var k = typeof list[i] + ":" + JSON.stringify(list[i]);
      if (!seen[k]) { seen[k] = true; out.push(list[i]); }
    }
    return out;
  };
  g.values = function (o) { return o == null ? [] : Object.keys(o).map(function (k) { return o[k]; }); };
  g.keys = function (o) { return o == null ? [] : Object.keys(o); };
})(this);`

var identRe = regexp.MustCompile(`^[A-Za-z_$][\w$]*$`)

// Evaluator is the goja evaluator. It is safe for concurrent use.
type Evaluator struct {
	timeout time.Duration
	mu      sync.Mutex
	libs    map[[32]byte]*goja.Program
}

var (
	_ core.Evaluator    = (*Evaluator)(nil)
	_ core.ExprAnalyzer = (*Evaluator)(nil)
)

// New returns an evaluator; timeout <= 0 means DefaultTimeout.
func New(timeout time.Duration) *Evaluator {
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	return &Evaluator{timeout: timeout, libs: map[[32]byte]*goja.Program{}}
}

// Render renders every template string in tmpl (string, []any or
// map[string]any, recursively). A string that is exactly one expression
// keeps the type of its value; otherwise values are stringified.
func (e *Evaluator) Render(ctx context.Context, env core.EvalEnv, tmpl any) (any, error) {
	if !hasTemplate(tmpl) {
		return tmpl, nil
	}
	var out any
	err := e.withRuntime(ctx, env, func(rt *goja.Runtime) error {
		var err error
		out, err = render(rt, tmpl)
		return err
	})
	return out, err
}

// Script runs code as the body of a function and returns its JSON result.
func (e *Evaluator) Script(ctx context.Context, env core.EvalEnv, code string) (any, error) {
	var out any
	err := e.withRuntime(ctx, env, func(rt *goja.Runtime) error {
		var err error
		out, err = run(rt, "script.js", "__json((function () {\n"+code+"\n})())")
		return err
	})
	return out, err
}

func (e *Evaluator) withRuntime(ctx context.Context, env core.EvalEnv, fn func(rt *goja.Runtime) error) error {
	rt := goja.New()
	ctx, cancel := context.WithTimeout(ctx, e.timeout)
	defer cancel()
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		select {
		case <-ctx.Done():
			rt.Interrupt(ctx.Err())
		case <-stop:
		}
	}()
	pre, err := e.compiled("prelude.js", prelude)
	if err != nil {
		return err
	}
	if _, err := rt.RunProgram(pre); err != nil {
		return jsError("prelude", err)
	}
	for i, src := range env.Lib {
		prg, err := e.compiled("lib.js", src)
		if err != nil {
			return fmt.Errorf("lib %d: %w", i, err)
		}
		if _, err := rt.RunProgram(prg); err != nil {
			return jsError(fmt.Sprintf("lib %d", i), err)
		}
	}
	if err := setScope(rt, env.Scope); err != nil {
		return err
	}
	return fn(rt)
}

// compiled returns a cached compiled program (prelude and libraries).
func (e *Evaluator) compiled(name, src string) (*goja.Program, error) {
	key := sha256.Sum256([]byte(src))
	e.mu.Lock()
	defer e.mu.Unlock()
	if p, ok := e.libs[key]; ok {
		return p, nil
	}
	p, err := goja.Compile(name, src, false)
	if err != nil {
		return nil, fmt.Errorf("compile: %w", err)
	}
	e.libs[key] = p
	return p, nil
}

func setScope(rt *goja.Runtime, scope map[string]any) error {
	names := make([]string, 0, len(scope))
	for k := range scope {
		if !identRe.MatchString(k) {
			return fmt.Errorf("scope name %q is not an identifier", k)
		}
		names = append(names, k)
	}
	sort.Strings(names)
	b, err := json.Marshal(scope)
	if err != nil {
		return fmt.Errorf("encode scope: %w", err)
	}
	if err := rt.Set("__scope", string(b)); err != nil {
		return fmt.Errorf("set scope: %w", err)
	}
	src := "var __s = JSON.parse(__scope);"
	for _, n := range names {
		src += fmt.Sprintf("var %s = __s[%q];", n, n)
	}
	if _, err := rt.RunString(src); err != nil {
		return jsError("scope", err)
	}
	return nil
}

func hasTemplate(v any) bool {
	switch t := v.(type) {
	case string:
		return isTemplate(t)
	case []any:
		for _, x := range t {
			if hasTemplate(x) {
				return true
			}
		}
	case map[string]any:
		for _, x := range t {
			if hasTemplate(x) {
				return true
			}
		}
	}
	return false
}

func render(rt *goja.Runtime, v any) (any, error) {
	switch t := v.(type) {
	case string:
		return renderString(rt, t)
	case []any:
		out := make([]any, len(t))
		for i, x := range t {
			r, err := render(rt, x)
			if err != nil {
				return nil, err
			}
			out[i] = r
		}
		return out, nil
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, x := range t {
			r, err := render(rt, x)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", k, err)
			}
			out[k] = r
		}
		return out, nil
	default:
		return v, nil
	}
}

func exprWrapper(code string) string {
	return "(function () { return (" + code + "\n); })()"
}

func renderString(rt *goja.Runtime, s string) (any, error) {
	segs, err := parseTemplate(s)
	if err != nil {
		return nil, err
	}
	if len(segs) == 1 && segs[0].isExpr {
		return run(rt, "template.js", "__json("+exprWrapper(segs[0].text)+")")
	}
	out := ""
	for _, seg := range segs {
		if !seg.isExpr {
			out += seg.text
			continue
		}
		v, err := rt.RunString("__str(" + exprWrapper(seg.text) + ")")
		if err != nil {
			return nil, jsError(seg.text, err)
		}
		out += v.String()
	}
	return out, nil
}

// run evaluates src, which must produce a JSON string or undefined.
func run(rt *goja.Runtime, name, src string) (any, error) {
	prg, err := goja.Compile(name, src, false)
	if err != nil {
		return nil, fmt.Errorf("compile: %w", err)
	}
	v, err := rt.RunProgram(prg)
	if err != nil {
		return nil, jsError(name, err)
	}
	if goja.IsUndefined(v) || goja.IsNull(v) {
		return nil, nil
	}
	var out any
	if err := json.Unmarshal([]byte(v.String()), &out); err != nil {
		return nil, fmt.Errorf("decode result: %w", err)
	}
	return out, nil
}

func jsError(what string, err error) error {
	var interrupted *goja.InterruptedError
	if errors.As(err, &interrupted) {
		return fmt.Errorf("%s: evaluation interrupted: %v", what, interrupted.Value())
	}
	return fmt.Errorf("%s: %w", what, err)
}

// CheckTemplate compiles every expression of a template string.
func (e *Evaluator) CheckTemplate(src string) (core.ExprInfo, error) {
	segs, err := parseTemplate(src)
	if err != nil {
		return core.ExprInfo{}, err
	}
	var all string
	for _, seg := range segs {
		if !seg.isExpr {
			continue
		}
		if _, err := goja.Compile("template.js", exprWrapper(seg.text), false); err != nil {
			return core.ExprInfo{}, fmt.Errorf("compile %q: %w", seg.text, err)
		}
		all += seg.text + "\n"
	}
	return core.ExprInfo{NodeRefs: nodeRefs(all)}, nil
}

// CheckScript compiles a script body.
func (e *Evaluator) CheckScript(src string) (core.ExprInfo, error) {
	if _, err := goja.Compile("script.js", "(function () {\n"+src+"\n})()", false); err != nil {
		return core.ExprInfo{}, fmt.Errorf("compile script: %w", err)
	}
	return core.ExprInfo{NodeRefs: nodeRefs(src)}, nil
}

// CheckLibrary compiles a library source.
func (e *Evaluator) CheckLibrary(src string) error {
	if _, err := goja.Compile("lib.js", src, false); err != nil {
		return fmt.Errorf("compile library: %w", err)
	}
	return nil
}
