package jira

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"orc/internal/core"
	"orc/internal/cp"
)

// ProxyName is the name of the proxy the jira plugin contributes.
const ProxyName = "jira"

// apiPrefix is the path of the Jira REST API the proxy serves.
const apiPrefix = "/rest/api/3/"

// proxyRoute is an allowed request: its method and path segments below
// apiPrefix, where "{key}" matches one issue key.
type proxyRoute struct {
	methods  []string
	segments []string
}

// proxyRoutes is only what the tools use; the nodes call Client directly.
var proxyRoutes = []proxyRoute{ //nolint:gochecknoglobals // constant list
	{[]string{http.MethodPost}, []string{"search", "jql"}},
	{[]string{http.MethodGet, http.MethodPut}, []string{"issue", "{key}"}},
	{[]string{http.MethodGet, http.MethodPost}, []string{"issue", "{key}", "comment"}},
	{[]string{http.MethodGet}, []string{"issue", "{key}", "editmeta"}},
}

func (r proxyRoute) matches(method string, segs []string) bool {
	if len(segs) != len(r.segments) {
		return false
	}
	for i, want := range r.segments {
		if want == "{key}" {
			if !issueKeyRE.MatchString(segs[i]) {
				return false
			}
		} else if segs[i] != want {
			return false
		}
	}
	for _, m := range r.methods {
		if m == method {
			return true
		}
	}
	return false
}

// jiraProxy is the control plane's proxy to Jira: it allows the requests
// of the tools and adds the Basic credentials.
type jiraProxy struct {
	base  *url.URL
	creds func(context.Context) (string, string, error)
	// check runs before a search request; nil checks nothing.
	check func(context.Context) error
}

var _ cp.Proxy = (*jiraProxy)(nil)

// newProxy takes the validated API URL (see checkConfig).
func newProxy(apiURL *url.URL, creds func(context.Context) (string, string, error), check func(context.Context) error) *jiraProxy {
	return &jiraProxy{base: apiURL, creds: creds, check: check}
}

// Prepare refuses a request outside the list, otherwise points it at the
// API URL with the credentials. A secret that does not resolve is a
// script failure, not a refusal.
func (p *jiraProxy) Prepare(ctx context.Context, _ string, _ core.SandboxAccess, req *http.Request) error {
	path := req.URL.Path
	rest, ok := strings.CutPrefix(path, apiPrefix)
	if !ok || strings.Contains(req.URL.EscapedPath(), "%") {
		return fmt.Errorf("%w: jira: %s %s is not allowed", cp.ErrRefused, req.Method, path)
	}
	segs := strings.Split(rest, "/")
	allowed := false
	for _, r := range proxyRoutes {
		if r.matches(req.Method, segs) {
			allowed = true
			break
		}
	}
	if !allowed {
		return fmt.Errorf("%w: jira: %s %s is not allowed", cp.ErrRefused, req.Method, path)
	}
	if p.check != nil && req.Method == http.MethodPost && rest == "search/jql" {
		if err := p.check(ctx); err != nil {
			return fmt.Errorf("proxy %s: %w: %w", ProxyName, cp.ErrScript, err)
		}
	}
	email, token, err := p.creds(ctx)
	if err != nil {
		return fmt.Errorf("proxy %s: %w: %w", ProxyName, cp.ErrScript, err)
	}
	req.URL.Scheme, req.URL.Host = p.base.Scheme, p.base.Host
	req.URL.Path = strings.TrimSuffix(p.base.Path, "/") + path
	req.URL.RawPath = ""
	req.Host = p.base.Host
	req.SetBasicAuth(email, token)
	return nil
}

// scriptClient is the control plane's client for the fetch of extension
// scripts: any method and path of the Jira REST API, at the API URL, with
// the plugin's credentials. Unlike jiraProxy it has no route list and is
// never granted to a sandbox.
type scriptClient struct {
	base  *url.URL
	creds func(context.Context) (string, string, error)
}

var _ cp.Proxy = (*scriptClient)(nil)

func newScriptClient(apiURL *url.URL, creds func(context.Context) (string, string, error)) *scriptClient {
	return &scriptClient{base: apiURL, creds: creds}
}

// Prepare refuses a path with a dot segment or a percent escape, otherwise
// points the request at the API URL with the credentials.
func (s *scriptClient) Prepare(ctx context.Context, _ string, _ core.SandboxAccess, req *http.Request) error {
	path := req.URL.Path
	if !strings.HasPrefix(path, "/") || strings.Contains(req.URL.EscapedPath(), "%") {
		return fmt.Errorf("%w: jira: %s %s is not allowed", cp.ErrRefused, req.Method, path)
	}
	for _, seg := range strings.Split(path, "/") {
		if seg == ".." || seg == "." {
			return fmt.Errorf("%w: jira: %s %s is not allowed", cp.ErrRefused, req.Method, path)
		}
	}
	email, token, err := s.creds(ctx)
	if err != nil {
		return fmt.Errorf("script client %s: %w: %w", ProxyName, cp.ErrScript, err)
	}
	req.URL.Scheme, req.URL.Host = s.base.Scheme, s.base.Host
	req.URL.Path = strings.TrimSuffix(s.base.Path, "/") + path
	req.URL.RawPath = ""
	req.Host = s.base.Host
	req.SetBasicAuth(email, token)
	return nil
}
