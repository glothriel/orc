package scriptplugin

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/dop251/goja"

	"orc/internal/core"
	"orc/internal/cp"
	"orc/internal/plugin"
	"orc/internal/script"
	"orc/internal/secret"
)

const (
	// jsTimeout bounds the JavaScript time of one call; time in the host
	// functions (fetch, secret) is not counted.
	jsTimeout = 5 * time.Second
	// fetchTimeout bounds one request of fetch.
	fetchTimeout = 30 * time.Second
	// maxFetchBody is the largest response body fetch reads.
	maxFetchBody = 8 << 20
)

// host is what the script of one plugin runs against on the control plane:
// the plugin's config, its secrets and its own proxies.
type host struct {
	p       *scriptPlugin
	conf    map[string]any
	refs    map[string]bool
	secrets *secret.Resolver
	// functions is the pool of the functions other plugins offer; a declared
	// function is looked up in it when called.
	functions *plugin.FunctionPool
	clock     core.Clock
	logger    *slog.Logger
	client    *http.Client
	// clients are what fetch reaches, by name: the proxies of a script
	// plugin, or the script clients of the plugin an extension extends.
	// fetch reaches no other.
	clients map[string]cp.Proxy
	// hookSecret is the ref webhookSecret() resolves in the hook of an
	// extension; "" for none, which makes the host answer 401.
	hookSecret string
}

func newHost(p *scriptPlugin, deps plugin.PluginDeps, conf map[string]any, refs []string) *host {
	h := &host{
		p: p, conf: conf, refs: map[string]bool{}, secrets: deps.Secrets, functions: deps.Functions, clock: deps.Clock, logger: deps.Logger,
		client: &http.Client{
			Timeout:       fetchTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
	for _, r := range refs {
		h.refs[r] = true
	}
	if h.logger == nil {
		h.logger = slog.New(slog.DiscardHandler)
	}
	return h
}

// env is one call of a script export: the runtime it runs in, and the
// refusal the script made.
type env struct {
	h      *host
	ctx    context.Context
	rt     *goja.Runtime
	refuse error
	// once limits fetch to one call (a node's run).
	once    bool
	fetched bool
}

// invoke calls export.path of the control plane file with the plugin's
// config (a copy) and the args that mk builds; mk's functions use e.
func (h *host) invoke(ctx context.Context, export string, path []string, mk func(e *env) []any) (any, *env, error) {
	e := &env{h: h, ctx: ctx}
	args := append([]any{h.confArg()}, mk(e)...)
	v, err := h.p.module.CallPath(ctx, jsTimeout, export, path, func(rt *goja.Runtime) error {
		e.rt = rt
		return e.installFunctions()
	}, args...)
	return v, e, err
}

// invokeNested is invoke for a call from a host function of a running call
// of the same module (fetch needing the proxy's prepare).
func (h *host) invokeNested(ctx context.Context, rt *goja.Runtime, export string, path []string, mk func(e *env) []any) (any, *env, error) {
	e := &env{h: h, ctx: ctx}
	args := append([]any{h.confArg()}, mk(e)...)
	v, err := h.p.module.CallNested(rt, export, path, func(rt *goja.Runtime) error {
		e.rt = rt
		return e.installFunctions()
	}, args...)
	return v, e, err
}

// installFunctions defines the functions the file declares in uses as globals
// (github.token()); nothing else of other plugins is defined. Each call
// looks the function up in the pool, so a plugin built later is found.
func (e *env) installFunctions() error {
	objs := map[string]*goja.Object{}
	for _, name := range e.h.p.uses {
		plug, fn, _ := strings.Cut(name, ".")
		o := objs[plug]
		if o == nil {
			o = e.rt.NewObject()
			objs[plug] = o
		}
		if err := o.Set(fn, e.functionFn(name)); err != nil {
			return fmt.Errorf("function %s: %w", name, err)
		}
	}
	for plug, o := range objs {
		if err := e.rt.Set(plug, o); err != nil {
			return fmt.Errorf("function %s: %w", plug, err)
		}
	}
	return nil
}

// functionFn is the script's view of the declared function name: it runs off
// the JavaScript clock with the helper deadline, and its failure is thrown.
func (e *env) functionFn(name string) func(goja.FunctionCall) goja.Value {
	return e.helper(func(call goja.FunctionCall) goja.Value {
		var fn cp.ScriptFunc
		if e.h.functions != nil {
			fn, _ = e.h.functions.Lookup(name)
		}
		if fn == nil {
			e.throw(fmt.Errorf("%s: no plugin offers this function", name))
		}
		args := make([]any, len(call.Arguments))
		for i, a := range call.Arguments {
			args[i] = a.Export()
		}
		v, err := cp.RunScriptFunc(e.ctx, 0, name, fn, args)
		if err != nil {
			e.throw(err)
		}
		return e.rt.ToValue(v)
	})
}

// confArg is the plugin's config as a read-only argument; an empty config is
// an empty object.
func (h *host) confArg() any {
	if h.conf == nil {
		return script.ReadOnly(map[string]any{})
	}
	return script.ReadOnly(h.conf)
}

// helper wraps a host function so that its time does not count against the
// timeout of the call.
func (e *env) helper(fn func(call goja.FunctionCall) goja.Value) func(call goja.FunctionCall) goja.Value {
	return e.h.p.module.Helper(func() *goja.Runtime { return e.rt }, fn)
}

// throw makes the script throw err.
func (e *env) throw(err error) {
	panic(e.rt.NewGoError(err))
}

func (e *env) arg(call goja.FunctionCall, i int) string {
	if len(call.Arguments) <= i || goja.IsUndefined(call.Arguments[i]) || goja.IsNull(call.Arguments[i]) {
		return ""
	}
	return call.Arguments[i].String()
}

// secretFn is secret(ref): it resolves a ref of the plugin's own config.
func (e *env) secretFn() func(goja.FunctionCall) goja.Value {
	return e.helper(func(call goja.FunctionCall) goja.Value {
		ref := e.arg(call, 0)
		if !e.h.refs[ref] {
			e.throw(fmt.Errorf("secret(%q): not a ref of plugins.%s", ref, e.h.p.name))
		}
		if e.h.secrets == nil {
			e.throw(errors.New("secret: no secret resolver"))
		}
		v, err := e.h.secrets.Resolve(e.ctx, ref)
		if err != nil {
			e.throw(fmt.Errorf("secret: %w", err))
		}
		return e.rt.ToValue(v)
	})
}

// notClient is the error of a fetch to a name that fetch does not reach.
func (h *host) notClient(name string) error {
	kind := "proxy"
	if h.p.extension {
		kind = "script client"
	}
	return fmt.Errorf("fetch: %q is not a %s of the plugin %q", name, kind, h.p.name)
}

// webhookSecretFn is webhookSecret(): the plugin's own webhook secret, for
// the hook of an extension to verify a delivery with.
func (e *env) webhookSecretFn() func(goja.FunctionCall) goja.Value {
	return e.helper(func(goja.FunctionCall) goja.Value {
		if e.h.hookSecret == "" {
			e.throw(fmt.Errorf("webhookSecret: plugins.%s has no webhook secret", e.h.p.name))
		}
		if e.h.secrets == nil {
			e.throw(errors.New("webhookSecret: no secret resolver"))
		}
		v, err := e.h.secrets.Resolve(e.ctx, e.h.hookSecret)
		if err != nil {
			e.throw(fmt.Errorf("webhookSecret: %w", err))
		}
		return e.rt.ToValue(v)
	})
}

// hookArg is the object a hook gets: the delivery and the helpers. A script
// plugin's hook has secret(ref); an extension's has webhookSecret() and no
// secret.
func (e *env) hookArg(delivery map[string]any) map[string]any {
	delivery["hmacSha256"] = e.hmacFn()
	if e.h.p.extension {
		delivery["webhookSecret"] = e.webhookSecretFn()
	} else {
		delivery["secret"] = e.secretFn()
	}
	return delivery
}

// refuseFn is refuse(message): it ends the call as a refusal.
func (e *env) refuseFn() func(goja.FunctionCall) goja.Value {
	return func(call goja.FunctionCall) goja.Value {
		e.refuse = fmt.Errorf("%w: %s", cp.ErrRefused, e.arg(call, 0))
		e.throw(e.refuse)
		return goja.Undefined()
	}
}

// hmacFn is hmacSha256(key, data): the hex digest.
func (e *env) hmacFn() func(goja.FunctionCall) goja.Value {
	return func(call goja.FunctionCall) goja.Value {
		mac := hmac.New(sha256.New, []byte(e.arg(call, 0)))
		mac.Write([]byte(e.arg(call, 1)))
		return e.rt.ToValue(hex.EncodeToString(mac.Sum(nil)))
	}
}

// fetchFn is fetch(proxy, path, opts), which resolves to the response of
// any status and rejects on a transport error.
func (e *env) fetchFn() func(goja.FunctionCall) goja.Value {
	return e.helper(func(call goja.FunctionCall) goja.Value {
		proxy := e.arg(call, 0)
		if _, ok := e.h.clients[proxy]; !ok {
			e.throw(e.h.notClient(proxy))
		}
		if e.once {
			if e.fetched {
				e.throw(errors.New("fetch: a node run may call fetch only once"))
			}
			e.fetched = true
		}
		promise, resolve, reject := e.rt.NewPromise()
		res, err := e.h.fetch(e.ctx, e.rt, e.arg(call, 0), e.arg(call, 1), call.Argument(2).Export())
		if err != nil {
			_ = reject(e.rt.NewGoError(err))
			return e.rt.ToValue(promise)
		}
		_ = resolve(e.response(res))
		return e.rt.ToValue(promise)
	})
}

// response is the script's view of a response: status, headers, text() and
// json().
func (e *env) response(r *fetchResult) goja.Value {
	o := e.rt.NewObject()
	_ = o.Set("status", r.status)
	_ = o.Set("headers", r.headers)
	_ = o.Set("text", func() string { return r.body })
	_ = o.Set("json", func(call goja.FunctionCall) goja.Value {
		parse, ok := goja.AssertFunction(e.rt.Get("JSON").ToObject(e.rt).Get("parse"))
		if !ok {
			e.throw(errors.New("json: JSON.parse is missing"))
		}
		v, err := parse(goja.Undefined(), e.rt.ToValue(r.body))
		if err != nil {
			panic(err)
		}
		return v
	})
	return o
}

type fetchResult struct {
	status  int
	headers map[string]any
	body    string
}

// fetch makes the request through the plugin's own proxy: the proxy's
// Prepare points it at the upstream with the credentials, then the client
// sends it. Any HTTP status is a result; only a transport error is an error.
func (h *host) fetch(ctx context.Context, rt *goja.Runtime, proxy, path string, opts any) (*fetchResult, error) {
	px, ok := h.clients[proxy]
	if !ok {
		return nil, h.notClient(proxy)
	}
	if !strings.HasPrefix(path, "/") {
		return nil, fmt.Errorf("fetch: the path %q must start with /", path)
	}
	method, headers, body, err := parseFetchOpts(opts)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://orc.invalid"+path, strings.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("fetch: %w", err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if err := cp.CheckPath(req.URL); err != nil {
		return nil, fmt.Errorf("fetch: %w", err)
	}
	// fetch runs inside a call of the module, on its runtime: prepare runs
	// nested in it.
	access := core.SandboxAccess{}
	prep := func() error { return px.Prepare(ctx, "", access, req) }
	if sp, ok := px.(*scriptProxy); ok && sp.h.p.module.Owns(rt) {
		prep = func() error { return sp.prepareNested(ctx, rt, access, req) }
	}
	if err := prep(); err != nil {
		return nil, fmt.Errorf("fetch: %w", err)
	}
	resp, err := h.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxFetchBody+1))
	if err != nil {
		return nil, fmt.Errorf("fetch: %w", err)
	}
	if len(b) > maxFetchBody {
		return nil, fmt.Errorf("fetch: the response is over %d bytes", maxFetchBody)
	}
	return &fetchResult{status: resp.StatusCode, headers: lowerHeaders(resp.Header), body: string(b)}, nil
}

func parseFetchOpts(opts any) (method string, headers map[string]string, body string, err error) {
	method = http.MethodGet
	o, ok := opts.(map[string]any)
	if opts != nil && !ok {
		return "", nil, "", errors.New("fetch: opts must be an object")
	}
	if m, ok := o["method"].(string); ok && m != "" {
		method = strings.ToUpper(m)
	}
	headers = map[string]string{}
	if hs, ok := o["headers"].(map[string]any); ok {
		for k, v := range hs {
			s, ok := v.(string)
			if !ok {
				return "", nil, "", fmt.Errorf("fetch: header %q must be a string", k)
			}
			headers[k] = s
		}
	}
	if b, ok := o["body"]; ok && b != nil {
		s, ok := b.(string)
		if !ok {
			return "", nil, "", errors.New("fetch: body must be a string")
		}
		body = s
	}
	return method, headers, body, nil
}

// lowerHeaders maps each lower-cased header name to its first value.
func lowerHeaders(h http.Header) map[string]any {
	out := map[string]any{}
	for _, k := range slices.Sorted(mapKeys(h)) {
		if len(h[k]) > 0 {
			out[strings.ToLower(k)] = h[k][0]
		}
	}
	return out
}

func mapKeys[V any](m map[string]V) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

// toURL parses the upstream a proxy's url() returned.
func toURL(v any) (*url.URL, error) {
	s, ok := v.(string)
	if !ok {
		return nil, errors.New("url(cfg) must return a string")
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("url(cfg) returned %q: not an http(s) URL", s)
	}
	return u, nil
}
