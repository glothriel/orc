package scriptplugin

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/dop251/goja"

	"orc/internal/core"
	"orc/internal/cp"
	"orc/internal/script"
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

// Prepare runs prepare(cfg, {req, grant, secret, refuse}), with the req and grant of
// cp.NewScriptReq and cp.ScriptGrant, then points the request at the
// upstream. refuse(message) is a refusal (403); any other failure of the
// script is cp.ErrScript.
func (px *scriptProxy) Prepare(ctx context.Context, _ string, access core.JobGrant, req *http.Request) error {
	return px.prepareWith(ctx, req, access, px.h.invoke)
}

// prepareNested is Prepare for a caller inside a call of the module.
func (px *scriptProxy) prepareNested(ctx context.Context, rt *goja.Runtime, access core.JobGrant, req *http.Request) error {
	return px.prepareWith(ctx, req, access, func(ctx context.Context, export string, path []string, mk func(e *env) []any) (any, *env, error) {
		return px.h.invokeNested(ctx, rt, export, path, mk)
	})
}

type invokeFunc func(ctx context.Context, export string, path []string, mk func(e *env) []any) (any, *env, error)

func (px *scriptProxy) prepareWith(ctx context.Context, req *http.Request, access core.JobGrant, invoke invokeFunc) error {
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

func (px *scriptProxy) runPrepare(ctx context.Context, req *http.Request, access core.JobGrant, invoke invokeFunc) error {
	var state *cp.ScriptReq
	_, e, err := invoke(ctx, "proxies", []string{px.key, "prepare"}, func(e *env) []any {
		return []any{script.ArgFunc(func(rt *goja.Runtime) (any, error) {
			reqObj, st, err := cp.NewScriptReq(rt, req)
			if err != nil {
				return nil, err
			}
			state = st
			return map[string]any{"req": reqObj, "grant": cp.ScriptGrant(access), "secret": e.secretFn(), "refuse": e.refuseFn()}, nil
		})}
	})
	if e.refuse != nil {
		return fmt.Errorf("proxy %s: %w", px.name, e.refuse)
	}
	if errors.Is(err, cp.ErrRefused) {
		return fmt.Errorf("proxy %s: %w", px.name, err)
	}
	if err != nil {
		return fmt.Errorf("proxy %s: %w: %w", px.name, cp.ErrScript, err)
	}
	if err := state.Apply(req); err != nil {
		return fmt.Errorf("proxy %s: %w: %w", px.name, cp.ErrScript, err)
	}
	return nil
}
