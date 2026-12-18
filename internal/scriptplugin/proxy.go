package scriptplugin

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/dop251/goja"

	"orc/internal/core"
	"orc/internal/cp"
)

// scriptProxy is a cp.Proxy over a proxies.<key> export: url(cfg) picks the
// upstream and prepare adds what the request needs.
type scriptProxy struct {
	h       *host
	name    string
	key     string
	base    *url.URL
	prepare bool
}

var _ cp.Proxy = (*scriptProxy)(nil)

// newProxy builds the proxy of the full name, evaluating url(cfg) once.
func (h *host) newProxy(full string) (*scriptProxy, error) {
	key := h.p.proxyKeys[full]
	def, _ := h.p.module.Value("proxies").(map[string]any)[key].(map[string]any)
	if !isFunc(def["url"]) {
		return nil, fmt.Errorf("%s: proxies.%s.url must be a function", h.p.cpPath, key)
	}
	if def["prepare"] != nil && !isFunc(def["prepare"]) {
		return nil, fmt.Errorf("%s: proxies.%s.prepare must be a function", h.p.cpPath, key)
	}
	v, _, err := h.invoke(context.Background(), "proxies", []string{key, "url"}, func(*env) []any { return nil })
	if err != nil {
		return nil, fmt.Errorf("%s: proxies.%s.url: %w", h.p.cpPath, key, err)
	}
	base, err := toURL(v)
	if err != nil {
		return nil, fmt.Errorf("%s: proxies.%s.%w", h.p.cpPath, key, err)
	}
	return &scriptProxy{h: h, name: full, key: key, base: base, prepare: def["prepare"] != nil}, nil
}

// Prepare runs prepare(cfg, {req, secret, refuse, settings}) on {method, path, query,
// headers} (header names lower-cased), then points the request at the
// upstream. settings are the egress settings the grant holds for this proxy
// ({} for none). refuse(message) is a refusal (403); any other failure of the
// script is cp.ErrScript.
func (px *scriptProxy) Prepare(ctx context.Context, _ string, access core.SandboxAccess, req *http.Request) error {
	return px.prepareWith(ctx, req, access, px.h.invoke)
}

// prepareNested is Prepare for a caller inside a call of the module.
func (px *scriptProxy) prepareNested(ctx context.Context, rt *goja.Runtime, access core.SandboxAccess, req *http.Request) error {
	return px.prepareWith(ctx, req, access, func(ctx context.Context, export string, path []string, mk func(e *env) []any) (any, *env, error) {
		return px.h.invokeNested(ctx, rt, export, path, mk)
	})
}

type invokeFunc func(ctx context.Context, export string, path []string, mk func(e *env) []any) (any, *env, error)

func (px *scriptProxy) prepareWith(ctx context.Context, req *http.Request, access core.SandboxAccess, invoke invokeFunc) error {
	if px.prepare {
		if err := px.runPrepare(ctx, req, access, invoke); err != nil {
			return err
		}
	}
	req.URL.Scheme, req.URL.Host = px.base.Scheme, px.base.Host
	req.URL.Path = strings.TrimSuffix(px.base.Path, "/") + req.URL.Path
	req.URL.RawPath = ""
	req.Host = px.base.Host
	return nil
}

func (px *scriptProxy) runPrepare(ctx context.Context, req *http.Request, access core.SandboxAccess, invoke invokeFunc) error {
	orig := lowerHeaders(req.Header)
	hdrs := map[string]any{}
	for k, v := range orig {
		hdrs[k] = v
	}
	reqObj := map[string]any{"method": req.Method, "path": req.URL.Path, "query": req.URL.RawQuery, "headers": hdrs}
	settings := map[string]any{}
	for k, v := range access.Egress[px.name] {
		settings[k] = v
	}
	_, e, err := invoke(ctx, "proxies", []string{px.key, "prepare"}, func(e *env) []any {
		return []any{map[string]any{"req": reqObj, "secret": e.secretFn(), "refuse": e.refuseFn(), "settings": settings}}
	})
	if e.refuse != nil {
		return fmt.Errorf("proxy %s: %w", px.name, e.refuse)
	}
	if err != nil {
		return fmt.Errorf("proxy %s: %w: %w", px.name, cp.ErrScript, err)
	}
	fail := func(format string, a ...any) error {
		return fmt.Errorf("proxy %s: %w: %w", px.name, cp.ErrScript, fmt.Errorf(format, a...))
	}
	p, ok := reqObj["path"].(string)
	if !ok || !strings.HasPrefix(p, "/") {
		return fail("req.path must be a string starting with /")
	}
	next := map[string]string{}
	for k, v := range hdrs {
		if v == nil {
			continue
		}
		s, ok := v.(string)
		if !ok {
			return fail("req.headers[%q] must be a string", k)
		}
		next[strings.ToLower(k)] = s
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
	return nil
}
