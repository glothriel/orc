package github

import (
	"context"
	"encoding/base64"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"orc/internal/core"
	"orc/internal/cp"
)

// ActionsProxy is the proxy through which github.workflow-run-logs reads the
// GitHub Actions API.
const ActionsProxy = "github/actions"

const apiUpstream = "https://api.github.com"

//nolint:gochecknoglobals // the upstream is a test hook, not an operator setting
var gitUpstream = "https://github.com"

// SetGitUpstream is for tests.
func SetGitUpstream(u string) (restore func()) {
	old := gitUpstream
	gitUpstream = u
	return func() { gitUpstream = old }
}

var (
	gitPathRE     = regexp.MustCompile(`^/([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+?)(?:\.git)?/(info/refs|git-upload-pack|git-receive-pack)$`)
	actionsPathRE = regexp.MustCompile(`^/repos/([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)/actions/(runs/[0-9]+/jobs|jobs/[0-9]+/logs)$`)
)

// proxySettings are the sandbox.access.github settings.
type proxySettings struct {
	read        []string // owner/name or owner/*
	push        []core.PushRef
	permissions map[string]string // as given; nil when not set
}

// readSettings validates and reads the settings of the github proxy: read
// (list of owner/name or owner/*), push (list of {repo, branch}) and
// permissions (map of permission to read, write or admin).
func readSettings(settings map[string]any) (proxySettings, error) {
	var s proxySettings
	for k, v := range settings {
		switch k {
		case "read":
			list, ok := v.([]any)
			if !ok {
				return s, fmt.Errorf("github: read must be a list of repositories")
			}
			for _, e := range list {
				r, ok := e.(string)
				if !ok || !validReadEntry(r) {
					return s, fmt.Errorf("github: read: %v is not a repository (owner/name or owner/*)", e)
				}
				s.read = append(s.read, r)
			}
		case "permissions":
			perms, err := readPermissions(v)
			if err != nil {
				return s, err
			}
			s.permissions = perms
		case "push":
			list, ok := v.([]any)
			if !ok {
				return s, fmt.Errorf("github: push must be a list of {repo, branch}")
			}
			for _, e := range list {
				m, ok := e.(map[string]any)
				if !ok {
					return s, fmt.Errorf("github: push: %v is not {repo, branch}", e)
				}
				repo, _ := m["repo"].(string)
				branch, _ := m["branch"].(string)
				if len(m) != 2 || !validRepo(repo) || branch == "" {
					return s, fmt.Errorf("github: push: %v is not {repo, branch}", e)
				}
				s.push = append(s.push, core.PushRef{Repo: repo, Branch: branch})
			}
		default:
			return s, fmt.Errorf("github: unknown setting %q (read, push, permissions)", k)
		}
	}
	return s, nil
}

// readPermissions reads the permissions setting: a map of permission name to
// read, write or admin.
func readPermissions(v any) (map[string]string, error) {
	out := map[string]string{}
	switch m := v.(type) {
	case map[string]any:
		for k, lv := range m {
			level, ok := lv.(string)
			if !ok {
				return nil, fmt.Errorf("github: permissions: %q must be read, write or admin", k)
			}
			out[k] = level
		}
	case map[string]string:
		maps.Copy(out, m)
	default:
		return nil, fmt.Errorf("github: permissions must be a map of permission to read, write or admin")
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("github: permissions must not be empty")
	}
	for k, level := range out {
		if k == "" || !slices.Contains([]string{"read", "write", "admin"}, level) {
			return nil, fmt.Errorf("github: permissions: %q must be read, write or admin", k)
		}
	}
	return out, nil
}

// validReadEntry accepts owner/name and owner/*.
func validReadEntry(r string) bool {
	return validRepo(r) || (core.CheckRepoPattern(r) == nil && strings.HasSuffix(r, "/*") && !strings.Contains(r, ".."))
}

var repoRE = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

func validRepo(r string) bool { return repoRE.MatchString(r) && !strings.Contains(r, "..") }

func inRepos(list []string, repo string) bool {
	return slices.ContainsFunc(list, func(r string) bool { return strings.EqualFold(r, repo) })
}

func refuse(format string, a ...any) error {
	return fmt.Errorf("%w: github: %s", cp.ErrRefused, fmt.Sprintf(format, a...))
}

// The hosts of the github proxy.
const (
	gitHost = "github.com"
	apiHost = "api.github.com"
	rawHost = "raw.githubusercontent.com"
)

// rawUpstream is the host of raw file downloads.
const rawUpstream = "https://raw.githubusercontent.com"

// defaultPermissions is what a token for fetch, API and raw requests may do
// unless the access says otherwise.
func defaultPermissions() map[string]string { return map[string]string{"contents": "read"} }

// installationAccount is implemented by a token source that knows the
// account its installation belongs to.
type installationAccount interface {
	Account() string
}

// gitProxyImpl is the CP side of the github proxy: git smart HTTP and plain
// downloads at github.com, the API and raw hosts, under the rules of the
// access, with the plugin's token.
type gitProxyImpl struct {
	repos  []string // plugins.github.repos (patterns): the ceiling of a push
	tokens TokenSource
	base   *url.URL // github.com
	api    *url.URL
	raw    *url.URL
}

var _ cp.RetryProxy = (*gitProxyImpl)(nil)

// Repeatable reports whether a request may be sent again after a 502, 503 or
// 504: the reads of a fetch may, a push (git-receive-pack) and anything that
// is not a git smart HTTP path may not.
func (p *gitProxyImpl) Repeatable(req *http.Request) bool {
	if req.URL.Host != "" && !strings.EqualFold(req.URL.Host, gitHost) {
		return false
	}
	m := gitPathRE.FindStringSubmatch(req.URL.Path)
	return m != nil && (m[3] == "info/refs" || m[3] == "git-upload-pack")
}

// RateLimited reports whether the response is a GitHub rate limit.
func (p *gitProxyImpl) RateLimited(resp *http.Response) bool { return githubRateLimited(resp) }

// githubRateLimited: a 403 or 429 that carries Retry-After or an exhausted
// X-Ratelimit-Remaining. A plain 403 is a refusal, not a rate limit.
func githubRateLimited(resp *http.Response) bool {
	if resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusTooManyRequests {
		return false
	}
	return resp.Header.Get("Retry-After") != "" || strings.TrimSpace(resp.Header.Get("X-Ratelimit-Remaining")) == "0"
}

func (p *gitProxyImpl) repoAllowed(repo string) bool {
	return core.MatchAnyRepo(p.repos, repo)
}

// Prepare dispatches on the host of the request: git and downloads at
// github.com, the API and raw hosts with a narrowed token.
func (p *gitProxyImpl) Prepare(ctx context.Context, _ string, access core.JobGrant, req *http.Request) error {
	host := strings.ToLower(req.URL.Host)
	if host == "" {
		return refuse("the request has no host")
	}
	set, err := readSettings(access.Access[gitProxy])
	if err != nil {
		return refuse("%v", err)
	}
	switch host {
	case gitHost:
		return p.prepareGit(ctx, access, set, req)
	case apiHost:
		return p.prepareToken(ctx, access, set, req, p.api)
	case rawHost:
		return p.prepareToken(ctx, access, set, req, p.raw)
	}
	return refuse("host %s is not served", host)
}

// readOnlyMethod is GET or HEAD.
func readOnlyMethod(m string) bool { return m == http.MethodGet || m == http.MethodHead }

// prepareToken serves the API and raw hosts: any method for an App token,
// GET and HEAD for a personal access token, which cannot be narrowed.
func (p *gitProxyImpl) prepareToken(ctx context.Context, access core.JobGrant, set proxySettings, req *http.Request, base *url.URL) error {
	_, scoped := p.tokens.(ScopedTokenSource)
	if !scoped && !readOnlyMethod(req.Method) {
		return refuse("%s %s: a personal access token cannot be narrowed, so only GET and HEAD are allowed", req.Method, req.URL.Host)
	}
	tok, err := p.fetchToken(ctx, access, set)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	cp.Target(base, req)
	return nil
}

// fetchScope is the scope of a token for reads: the read entries narrow it
// to repositories of the installation's account; without read it is the
// whole installation.
func (p *gitProxyImpl) fetchScope(access core.JobGrant, set proxySettings) (TokenScope, error) {
	scope := TokenScope{Permissions: defaultPermissions()}
	if set.permissions != nil {
		scope.Permissions = set.permissions
	}
	if len(set.read) == 0 {
		return scope, nil
	}
	acct := ""
	if a, ok := p.tokens.(installationAccount); ok {
		acct = a.Account()
	}
	if acct == "" {
		return scope, nil // a personal access token is not narrowed
	}
	var names []string
	for _, r := range set.read {
		owner, name, _ := strings.Cut(r, "/")
		if !strings.EqualFold(owner, acct) {
			return scope, refuse("read %s: the installation does not cover the owner %s", r, owner)
		}
		if name == "*" {
			return scope, nil // the whole installation
		}
		names = append(names, name)
	}
	for _, r := range access.Repos { // the workspace's own repositories stay fetchable
		if owner, name, ok := strings.Cut(r, "/"); ok && strings.EqualFold(owner, acct) {
			names = append(names, name)
		}
	}
	scope.Repositories = slices.Compact(slices.Sorted(slices.Values(names)))
	return scope, nil
}

func (p *gitProxyImpl) fetchToken(ctx context.Context, access core.JobGrant, set proxySettings) (string, error) {
	scope, err := p.fetchScope(access, set)
	if err != nil {
		return "", err
	}
	return p.token(ctx, scope)
}

// token gives the token of scope; a personal access token has one scope.
func (p *gitProxyImpl) token(ctx context.Context, scope TokenScope) (string, error) {
	var tok string
	var err error
	if s, ok := p.tokens.(ScopedTokenSource); ok {
		tok, err = s.ScopedToken(ctx, scope)
	} else {
		tok, err = p.tokens.Token(ctx)
	}
	if err != nil {
		return "", fmt.Errorf("github: token: %w: %w", cp.ErrScript, err)
	}
	return tok, nil
}

// prepareGit enforces paths, methods, fetch and push rules at github.com,
// then sets the credential. A GET or HEAD that is not git smart HTTP goes
// without a credential.
func (p *gitProxyImpl) prepareGit(ctx context.Context, access core.JobGrant, set proxySettings, req *http.Request) error {
	m := gitPathRE.FindStringSubmatch(req.URL.Path)
	if m == nil {
		if !readOnlyMethod(req.Method) {
			return refuse("%s %s: only git smart HTTP and GET or HEAD downloads are allowed", req.Method, req.URL.Path)
		}
		req.Header.Del("Authorization")
		cp.Target(p.base, req)
		return nil
	}
	repo, op := m[1]+"/"+m[2], m[3]
	own := inRepos(access.Repos, repo)
	pushes := append(slices.Clone(access.Push), set.push...)
	mayPush := slices.ContainsFunc(pushes, func(r core.PushRef) bool { return r.Valid() && strings.EqualFold(r.Repo, repo) })
	pushing := op == "git-receive-pack" || req.URL.Query().Get("service") == "git-receive-pack"
	if pushing && !own && !p.repoAllowed(repo) {
		return refuse("repository %s is not allowed", repo)
	}
	// a fetch is open unless read narrows it; the workspace's own repositories always
	if !pushing && !own && len(set.read) > 0 && !core.MatchAnyRepo(set.read, repo) {
		return refuse("repository %s is not allowed", repo)
	}
	switch op {
	case "info/refs":
		svc := req.URL.Query().Get("service")
		if req.Method != http.MethodGet || (svc != "git-upload-pack" && svc != "git-receive-pack") {
			return refuse("%s %s", req.Method, req.URL.Path)
		}
		if svc == "git-receive-pack" && !mayPush {
			return refuse("push to %s: this access is read only", repo)
		}
	default:
		if req.Method != http.MethodPost {
			return refuse("%s %s", req.Method, req.URL.Path)
		}
		if op == "git-receive-pack" {
			if err := p.checkPush(ctx, req, repo, mayPush, pushes); err != nil {
				return err
			}
		}
	}
	var tok string
	var err error
	if pushing {
		// permissions shape the fetch, API and raw tokens only: a push always
		// gets the installation's unnarrowed token, which can push
		tok, err = p.token(ctx, TokenScope{})
	} else {
		tok, err = p.fetchToken(ctx, access, set)
	}
	if err != nil {
		return err
	}
	req.URL.Path = "/" + repo + ".git/" + op
	req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte("x-access-token:"+tok)))
	cp.Target(p.base, req)
	return nil
}

func (p *gitProxyImpl) checkPush(ctx context.Context, req *http.Request, repo string, mayPush bool, pushes []core.PushRef) error {
	if !mayPush {
		return refuse("push to %s: this access is read only", repo)
	}
	refs, err := cp.PushRefs(ctx, req)
	if err != nil {
		return err
	}
	for _, ref := range refs {
		if t, isTag := strings.CutPrefix(ref, "refs/tags/"); isTag {
			if !slices.ContainsFunc(pushes, func(r core.PushRef) bool { return r.Valid() && strings.EqualFold(r.Repo, repo) && r.Tag == t }) {
				return refuse("push to %s: tag %s is not this access's", repo, t)
			}
			continue
		}
		b, ok := strings.CutPrefix(ref, "refs/heads/")
		if !ok {
			return refuse("push to %s: %s is not a branch", repo, ref)
		}
		if !slices.ContainsFunc(pushes, func(r core.PushRef) bool { return strings.EqualFold(r.Repo, repo) && r.Branch == b && r.Valid() }) {
			return refuse("push to %s: branch %s is not this access's", repo, b)
		}
	}
	return nil
}

// actionsProxyImpl is the CP side of github/actions: the read-only paths of
// jobs and job logs of the repository named by the access's settings.
type actionsProxyImpl struct {
	repos []string
	token func(context.Context) (string, error)
	base  *url.URL
}

var _ cp.RetryProxy = (*actionsProxyImpl)(nil)

// Repeatable is false: the Actions API has no git paths, and its GETs are
// repeated anyway.
func (p *actionsProxyImpl) Repeatable(*http.Request) bool { return false }

// RateLimited reports whether the response is a GitHub rate limit.
func (p *actionsProxyImpl) RateLimited(resp *http.Response) bool { return githubRateLimited(resp) }

// Prepare allows GET of a run's jobs and a job's logs for the repository of
// the settings, if it is inside the plugin's repos.
func (p *actionsProxyImpl) Prepare(ctx context.Context, _ string, access core.JobGrant, req *http.Request) error {
	repo, _ := access.Access[ActionsProxy]["repo"].(string)
	if !validRepo(repo) {
		return refuse("%s needs the setting repo (owner/name)", ActionsProxy)
	}
	if !core.MatchAnyRepo(p.repos, repo) {
		return refuse("repository %s is not in plugins.github.repos", repo)
	}
	m := actionsPathRE.FindStringSubmatch(req.URL.Path)
	if req.Method != http.MethodGet || m == nil || !strings.EqualFold(m[1], repo) {
		return refuse("%s %s is not allowed", req.Method, req.URL.Path)
	}
	tok, err := p.token(ctx)
	if err != nil {
		return fmt.Errorf("github: token: %w: %w", cp.ErrScript, err)
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	cp.Target(p.base, req)
	return nil
}

// scriptClientImpl is the CP side of the script client github: any method
// and path of the REST API (and GraphQL) at api_url with the plugin's token.
// It has no allow-list and no sandbox side; only extension scripts reach it.
type scriptClientImpl struct {
	token func(context.Context) (string, error)
	base  *url.URL
}

// Prepare refuses a relative path or one with a .. segment, then sets the
// credential and the target.
func (p *scriptClientImpl) Prepare(ctx context.Context, _ string, _ core.JobGrant, req *http.Request) error {
	path := req.URL.Path
	if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") || slices.Contains(strings.Split(path, "/"), "..") {
		return refuse("%q is not an absolute path without ..", path)
	}
	tok, err := p.token(ctx)
	if err != nil {
		return fmt.Errorf("github: token: %w: %w", cp.ErrScript, err)
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	cp.Target(p.base, req)
	return nil
}

// newScriptClients returns the script client github.
func newScriptClients(tokens TokenSource, apiURL string) (map[string]cp.Proxy, error) {
	if apiURL == "" {
		apiURL = apiUpstream
	}
	api, err := url.Parse(apiURL)
	if err != nil {
		return nil, fmt.Errorf("config: plugins.github.api_url: %w", err)
	}
	return map[string]cp.Proxy{SourceName: &scriptClientImpl{token: tokens.Token, base: api}}, nil
}

func newProxies(repos []string, tokens TokenSource, apiURL string) (map[string]cp.Proxy, error) {
	git, err := url.Parse(gitUpstream)
	if err != nil {
		return nil, fmt.Errorf("github: git upstream: %w", err)
	}
	if apiURL == "" {
		apiURL = apiUpstream
	}
	api, err := url.Parse(apiURL)
	if err != nil {
		return nil, fmt.Errorf("config: plugins.github.api_url: %w", err)
	}
	raw, err := url.Parse(rawUpstream)
	if err != nil {
		return nil, fmt.Errorf("github: raw upstream: %w", err)
	}
	tok := tokens.Token
	return map[string]cp.Proxy{
		gitProxy:     &gitProxyImpl{repos: repos, tokens: tokens, base: git, api: api, raw: raw},
		ActionsProxy: &actionsProxyImpl{repos: repos, token: tok, base: api},
	}, nil
}
