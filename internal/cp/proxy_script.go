package cp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dop251/goja"

	"orc/internal/core"
	"orc/internal/script"
	"orc/internal/secret"
)

// ErrScript marks a proxy whose prepare script failed: it threw, timed out,
// or a helper it called failed. The request is answered 502.
var ErrScript = errors.New("proxy script failed")

const (
	// scriptTimeout bounds the JavaScript execution of one prepare call;
	// the time in Go helpers does not count.
	scriptTimeout = 2 * time.Second
	// helperTimeout is the deadline of every Go helper a script calls.
	helperTimeout = 30 * time.Second
)

// ScriptParams are the parameter names a prepare script is compiled with
// (script.Compile). The functions of plugins are globals named after the
// plugin (github.token()).
var ScriptParams = []string{"req", "access", "secret", "refuse", "git"} //nolint:gochecknoglobals // constant list

// ScriptFunc is a Go function a prepare script calls, contributed by a
// plugin. It gets the request's ctx with the helper deadline and the
// script's arguments as Go values.
type ScriptFunc func(ctx context.Context, args []any) (any, error)

// ScriptProxy prepares requests with a script: the script sees the
// request and the access, may change the path and headers, and refuses
// or fails. After it the request goes to Base.
type ScriptProxy struct {
	// Name is the proxy's name, in errors.
	Name string
	// Base is the proxy's url: the request goes there, its path prefix
	// first, then the request's path.
	Base *url.URL
	// Script is compiled with ScriptParams.
	Script *script.Script
	// Funcs are the plugin functions, by "<plugin>.<function>".
	Funcs map[string]ScriptFunc
	// Secrets resolves the refs secret(ref) takes.
	Secrets *secret.Resolver

	// ScriptTimeout and HelperTimeout override the defaults when set.
	ScriptTimeout time.Duration
	HelperTimeout time.Duration
}

var _ Proxy = (*ScriptProxy)(nil)

// call is the state of one Prepare.
type call struct {
	u      *ScriptProxy
	ctx    context.Context //nolint:containedctx // the request's ctx, for the helpers of one call
	req    *http.Request
	mu     sync.Mutex
	failed error // the first error of a helper or refuse
}

func (c *call) fail(err error) {
	c.mu.Lock()
	if c.failed == nil {
		c.failed = err
	}
	c.mu.Unlock()
}

// Prepare runs the script and points req at Base.
func (u *ScriptProxy) Prepare(ctx context.Context, _ string, access core.SandboxAccess, req *http.Request) error {
	c := &call{u: u, ctx: ctx, req: req}
	var reqObj *goja.Object
	var hdrs *headerObject
	origHeaders := map[string]string{}
	for k, v := range req.Header {
		origHeaders[strings.ToLower(k)] = strings.Join(v, ", ")
	}
	timeout := u.ScriptTimeout
	if timeout == 0 {
		timeout = scriptTimeout
	}
	_, err := u.Script.Run(ctx, timeout, func(rt *goja.Runtime) error {
		reqObj = rt.NewObject()
		query := map[string]string{}
		for k, v := range req.URL.Query() {
			if len(v) > 1 {
				err := fmt.Errorf("%w: query parameter %q is repeated", ErrRefused, k)
				c.fail(err)
				return err
			}
			query[k] = v[0]
		}
		hdrs = newHeaderObject(rt, origHeaders)
		push := make([]any, 0, len(access.Push))
		for _, p := range access.Push {
			if p.Branch == "" {
				continue // tag entries are not listed
			}
			push = append(push, map[string]any{"repo": p.Repo, "branch": p.Branch})
		}
		egress := make(map[string]any, len(access.Egress))
		for name, settings := range access.Egress {
			egress[name] = settings
		}
		repos := make([]any, 0, len(access.Repos))
		for _, r := range access.Repos {
			repos = append(repos, r)
		}
		for k, v := range map[string]any{"method": req.Method, "path": req.URL.Path, "query": query, "headers": rt.NewDynamicObject(hdrs)} {
			if err := reqObj.Set(k, v); err != nil {
				return fmt.Errorf("req.%s: %w", k, err)
			}
		}
		set := func(k string, v any) error { return rt.Set(k, v) }
		if err := set("req", reqObj); err != nil {
			return err
		}
		if err := set("access", map[string]any{"job": access.Job, "push": push, "egress": egress, "repos": repos}); err != nil {
			return err
		}
		if err := set("secret", c.native(rt, "secret", false, func(ctx context.Context, args []any) (any, error) {
			if len(args) != 1 {
				return nil, errors.New("secret(ref) takes one argument")
			}
			ref, _ := args[0].(string)
			if u.Secrets == nil {
				return nil, fmt.Errorf("secret %q: no secret resolver", ref)
			}
			return u.Secrets.Resolve(ctx, ref)
		})); err != nil {
			return err
		}
		if err := set("refuse", rt.ToValue(func(call goja.FunctionCall) goja.Value {
			msg := ""
			if len(call.Arguments) > 0 {
				msg = call.Argument(0).String()
			}
			err := fmt.Errorf("%w: %s", ErrRefused, msg)
			c.fail(err)
			panic(rt.NewGoError(err))
		})); err != nil {
			return err
		}
		objs := map[string]*goja.Object{"git": rt.NewObject()}
		if err := objs["git"].Set("pushRefs", c.native(rt, "git.pushRefs", true, c.pushRefs)); err != nil {
			return fmt.Errorf("git.pushRefs: %w", err)
		}
		for _, name := range slices.Sorted(mapKeys(u.Funcs)) {
			plugin, fn, ok := strings.Cut(name, ".")
			if !ok || plugin == "git" {
				return fmt.Errorf("function %q: expected <plugin>.<function>", name)
			}
			o := objs[plugin]
			if o == nil {
				o = rt.NewObject()
				objs[plugin] = o
			}
			if err := o.Set(fn, c.native(rt, name, true, u.Funcs[name])); err != nil {
				return fmt.Errorf("function %s: %w", name, err)
			}
		}
		for k, o := range objs {
			if err := set(k, o); err != nil {
				return err
			}
		}
		return nil
	})
	c.mu.Lock()
	failed := c.failed
	c.mu.Unlock()
	if failed != nil {
		if errors.Is(failed, ErrRefused) {
			return fmt.Errorf("proxy %s: %w", u.Name, failed)
		}
		return fmt.Errorf("proxy %s: %w: %w", u.Name, ErrScript, failed)
	}
	if err != nil {
		return fmt.Errorf("proxy %s: %w: %w", u.Name, ErrScript, err)
	}
	return u.apply(reqObj, hdrs, origHeaders, req)
}

func mapKeys[K comparable, V any](m map[K]V) func(yield func(K) bool) {
	return func(yield func(K) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

// apply reads the changed path and headers back from the script's req and
// points req at Base.
func (u *ScriptProxy) apply(obj *goja.Object, hdrs *headerObject, orig map[string]string, req *http.Request) error {
	fail := func(format string, a ...any) error {
		return fmt.Errorf("proxy %s: %w: %s", u.Name, ErrScript, fmt.Sprintf(format, a...))
	}
	p, ok := obj.Get("path").Export().(string)
	if !ok || !strings.HasPrefix(p, "/") {
		return fail("req.path must be a string starting with /")
	}
	next := map[string]string{}
	for k, v := range hdrs.m {
		if v == nil {
			continue
		}
		str, ok := v.Export().(string)
		if !ok {
			return fail("req.headers[%q] must be a string", k)
		}
		next[k] = str
	}
	for k := range orig {
		if _, ok := next[k]; !ok {
			req.Header.Del(k)
		}
	}
	for k, v := range next {
		if o, ok := orig[k]; !ok || o != v {
			req.Header.Set(k, v)
		}
	}
	req.URL.Path = p
	Target(u.Base, req)
	return nil
}

// native wraps a Go function for the script: it runs with the helper
// deadline on the request's ctx, off the script's interrupt clock, and
// its error is recorded and thrown. A call that outlasts the deadline
// fails naming it, whether or not fn watches the ctx.
func (c *call) native(rt *goja.Runtime, name string, helper bool, fn ScriptFunc) func(goja.FunctionCall) goja.Value {
	body := func(call goja.FunctionCall) goja.Value {
		args := make([]any, len(call.Arguments))
		for i, a := range call.Arguments {
			args[i] = a.Export()
		}
		v, err := RunScriptFunc(c.ctx, c.u.HelperTimeout, name, fn, args)
		if err != nil {
			c.fail(err)
			panic(rt.NewGoError(err))
		}
		return rt.ToValue(v)
	}
	if !helper {
		return body
	}
	return c.u.Script.Helper(body)
}

// RunScriptFunc runs fn the way a script function runs for every script: with
// the helper deadline d (helperTimeout when 0) on parent, and a call that
// outlasts it fails naming it, whether or not fn watches the ctx. The error
// is prefixed with name; the caller throws it in the script.
func RunScriptFunc(parent context.Context, d time.Duration, name string, fn ScriptFunc, args []any) (any, error) {
	if d == 0 {
		d = helperTimeout
	}
	ctx, cancel := context.WithTimeout(parent, d)
	defer cancel()
	type result struct {
		v   any
		err error
	}
	done := make(chan result, 1)
	go func() {
		v, err := fn(ctx, args)
		done <- result{v, err}
	}()
	var r result
	select {
	case r = <-done:
	case <-ctx.Done():
		r.err = ctx.Err()
	}
	if r.err != nil {
		if errors.Is(r.err, context.DeadlineExceeded) && parent.Err() == nil {
			return nil, fmt.Errorf("%s: timed out after %s: %w", name, d, r.err)
		}
		return nil, fmt.Errorf("%s: %w", name, r.err)
	}
	return r.v, nil
}

// pushRefs is git.pushRefs(req): the refs the request updates. The body
// stays readable by the upstream.
func (c *call) pushRefs(ctx context.Context, _ []any) (any, error) {
	refs, err := PushRefs(ctx, c.req)
	if err != nil {
		return nil, err
	}
	out := make([]any, len(refs))
	for i, ref := range refs {
		out[i] = ref
	}
	return out, nil
}

// PushRefs returns the refs a git-receive-pack request updates; the body
// stays readable by the upstream. A request it cannot read is refused
// (ErrRefused).
func PushRefs(ctx context.Context, req *http.Request) ([]string, error) {
	if enc := req.Header.Get("Content-Encoding"); enc != "" && enc != "identity" {
		return nil, fmt.Errorf("%w: Content-Encoding %s", ErrRefused, enc)
	}
	if req.Body == nil {
		return nil, fmt.Errorf("%w: %w: no body", ErrRefused, errBadPush)
	}
	var head bytes.Buffer
	body := req.Body
	type result struct {
		refs []string
		err  error
	}
	done := make(chan result, 1)
	go func() {
		refs, err := pushRefs(io.TeeReader(body, &head))
		done <- result{refs, err}
	}()
	select {
	case r := <-done:
		if r.err != nil {
			return nil, fmt.Errorf("%w: %w", ErrRefused, r.err)
		}
		req.Body = struct {
			io.Reader
			io.Closer
		}{io.MultiReader(&head, body), body}
		return r.refs, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("git.pushRefs: %w", ctx.Err())
	}
}

// headerObject is req.headers in the script: an object whose keys are
// case-insensitive (stored lowercase), so a script reads, sets and deletes a
// header whatever its spelling and nothing depends on the order of keys.
type headerObject struct {
	m map[string]goja.Value
}

func newHeaderObject(rt *goja.Runtime, orig map[string]string) *headerObject {
	h := &headerObject{m: map[string]goja.Value{}}
	for k, v := range orig {
		h.m[k] = rt.ToValue(v)
	}
	return h
}

func (h *headerObject) Get(key string) goja.Value {
	if v, ok := h.m[strings.ToLower(key)]; ok {
		return v
	}
	return nil
}

func (h *headerObject) Set(key string, val goja.Value) bool {
	h.m[strings.ToLower(key)] = val
	return true
}

func (h *headerObject) Has(key string) bool {
	_, ok := h.m[strings.ToLower(key)]
	return ok
}

func (h *headerObject) Delete(key string) bool {
	delete(h.m, strings.ToLower(key))
	return true
}

func (h *headerObject) Keys() []string { return slices.Sorted(mapKeys(h.m)) }
