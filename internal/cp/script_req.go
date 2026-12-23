package cp

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/dop251/goja"

	"orc/internal/core"
)

// ScriptReq is the Go state behind the `req` a prepare script sees: `method`,
// `host` (read only), `path`, `query` (a map of strings) and `headers` (an object whose keys are
// case-insensitive). It is built by NewScriptReq for every prepare script, in
// orc.yaml and in script plugins, and Apply reads the changed `path` and
// headers back. The state is on the Go side, so Apply needs no runtime.
type ScriptReq struct {
	rt      *goja.Runtime
	method  string
	host    string // the original host of the request, read only
	path    any    // the exported value of req.path
	query   map[string]string
	headers map[string]any // lower-case name -> exported value; nil entries are skipped
	orig    map[string]string
	extra   map[string]goja.Value
}

// NewScriptReq builds req for a script on rt. A request that repeats a query
// parameter is refused (ErrRefused), naming the parameter.
func NewScriptReq(rt *goja.Runtime, req *http.Request) (*goja.Object, *ScriptReq, error) {
	query := map[string]string{}
	for k, v := range req.URL.Query() {
		if len(v) > 1 {
			return nil, nil, fmt.Errorf("%w: query parameter %q is repeated", ErrRefused, k)
		}
		query[k] = v[0]
	}
	orig := map[string]string{}
	for k, v := range req.Header {
		orig[strings.ToLower(k)] = strings.Join(v, ", ")
	}
	s := &ScriptReq{
		rt: rt, method: req.Method, host: req.URL.Host, path: req.URL.Path, query: query,
		headers: make(map[string]any, len(orig)), orig: orig, extra: map[string]goja.Value{},
	}
	for k, v := range orig {
		s.headers[k] = v
	}
	return rt.NewDynamicObject(s), s, nil
}

// Get implements goja.DynamicObject.
func (s *ScriptReq) Get(key string) goja.Value {
	switch key {
	case "method":
		return s.rt.ToValue(s.method)
	case "host":
		return s.rt.ToValue(s.host)
	case "path":
		return s.rt.ToValue(s.path)
	case "query":
		return s.rt.ToValue(s.query)
	case "headers":
		return s.rt.NewDynamicObject(scriptHeaders{s})
	}
	return s.extra[key]
}

// Set implements goja.DynamicObject.
func (s *ScriptReq) Set(key string, val goja.Value) bool {
	switch key {
	case "host":
		// read only
	case "path":
		s.path = val.Export()
	case "method":
		s.method, _ = val.Export().(string)
	default:
		s.extra[key] = val
	}
	return true
}

// Has implements goja.DynamicObject.
func (s *ScriptReq) Has(key string) bool {
	switch key {
	case "method", "path", "query", "headers":
		return true
	}
	_, ok := s.extra[key]
	return ok
}

// Delete implements goja.DynamicObject.
func (s *ScriptReq) Delete(key string) bool {
	switch key {
	case "path":
		s.path = nil
	case "method", "query", "headers":
		return false
	}
	delete(s.extra, key)
	return true
}

// Keys implements goja.DynamicObject.
func (s *ScriptReq) Keys() []string {
	return append([]string{"method", "path", "query", "headers"}, slices.Sorted(mapKeys(s.extra))...)
}

// scriptHeaders is req.headers: keys are stored lower-case, so a script reads,
// sets and deletes a header in any spelling.
type scriptHeaders struct{ s *ScriptReq }

func (h scriptHeaders) Get(key string) goja.Value {
	if v, ok := h.s.headers[strings.ToLower(key)]; ok && v != nil {
		return h.s.rt.ToValue(v)
	}
	return nil
}

func (h scriptHeaders) Set(key string, val goja.Value) bool {
	h.s.headers[strings.ToLower(key)] = val.Export()
	return true
}

func (h scriptHeaders) Has(key string) bool {
	_, ok := h.s.headers[strings.ToLower(key)]
	return ok
}

func (h scriptHeaders) Delete(key string) bool {
	delete(h.s.headers, strings.ToLower(key))
	return true
}

func (h scriptHeaders) Keys() []string { return slices.Sorted(mapKeys(h.s.headers)) }

// Apply writes the script's changes to req: the headers it set or deleted and
// the path. An invalid path or header value is an error (not ErrScript: the
// caller wraps it).
func (s *ScriptReq) Apply(req *http.Request) error {
	p, ok := s.path.(string)
	if !ok || !strings.HasPrefix(p, "/") {
		return errors.New("req.path must be a string starting with /")
	}
	next := map[string]string{}
	for k, v := range s.headers {
		if v == nil {
			continue
		}
		str, ok := v.(string)
		if !ok {
			return fmt.Errorf("req.headers[%q] must be a string", k)
		}
		next[k] = str
	}
	for k := range s.orig {
		if _, ok := next[k]; !ok {
			req.Header.Del(k)
		}
	}
	for k, v := range next {
		if o, ok := s.orig[k]; !ok || o != v {
			req.Header.Set(k, v)
		}
	}
	req.URL.Path = p
	return nil
}

// ScriptGrant is the `grant` a prepare script sees: `job`, `push` (the
// branches the job may push), `repos` and `access` (the sandbox access
// settings by proxy name).
func ScriptGrant(grant core.JobGrant) map[string]any {
	push := make([]any, 0, len(grant.Push))
	for _, p := range grant.Push {
		if p.Branch == "" {
			continue // tag entries are not listed
		}
		push = append(push, map[string]any{"repo": p.Repo, "branch": p.Branch})
	}
	access := make(map[string]any, len(grant.Access))
	for name, settings := range grant.Access {
		access[name] = settings
	}
	repos := make([]any, 0, len(grant.Repos))
	for _, r := range grant.Repos {
		repos = append(repos, r)
	}
	return map[string]any{"job": grant.Job, "push": push, "access": access, "repos": repos}
}
