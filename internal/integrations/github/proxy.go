package github

import (
	"context"
	"encoding/base64"
	"fmt"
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
const ActionsProxy = "github-actions"

const (
	gitUpstream = "https://github.com"
	apiUpstream = "https://api.github.com"
)

var (
	gitPathRE     = regexp.MustCompile(`^/([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+?)(?:\.git)?/(info/refs|git-upload-pack|git-receive-pack)$`)
	actionsPathRE = regexp.MustCompile(`^/repos/([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)/actions/(runs/[0-9]+/jobs|jobs/[0-9]+/logs)$`)
)

// proxySettings are the sandbox.egress.github settings.
type proxySettings struct {
	read []string
	push []core.PushRef
}

// readSettings validates and reads the settings of the github proxy: read
// (list of repositories) and push (list of {repo, branch}).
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
				if !ok || !validRepo(r) {
					return s, fmt.Errorf("github: read: %v is not a repository (owner/name)", e)
				}
				s.read = append(s.read, r)
			}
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
			return s, fmt.Errorf("github: unknown setting %q (read, push)", k)
		}
	}
	return s, nil
}

var repoRE = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

func validRepo(r string) bool { return repoRE.MatchString(r) && !strings.Contains(r, "..") }

func inRepos(list []string, repo string) bool {
	return slices.ContainsFunc(list, func(r string) bool { return strings.EqualFold(r, repo) })
}

func refuse(format string, a ...any) error {
	return fmt.Errorf("%w: github: %s", cp.ErrRefused, fmt.Sprintf(format, a...))
}

// gitProxyImpl is the CP side of the github proxy: git smart HTTP to
// github.com under the rules of the access, with the plugin's token.
type gitProxyImpl struct {
	repos []string // plugins.github.repos (patterns)
	token func(context.Context) (string, error)
	base  *url.URL
}

var _ cp.RetryProxy = (*gitProxyImpl)(nil)

// Repeatable reports whether a request may be sent again after a 502, 503 or
// 504: the reads of a fetch may, a push (git-receive-pack) and anything that
// is not a git smart HTTP path may not.
func (p *gitProxyImpl) Repeatable(req *http.Request) bool {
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

// Prepare enforces paths, methods, fetch and push rules, then sets the
// credential.
func (p *gitProxyImpl) Prepare(ctx context.Context, _ string, access core.SandboxAccess, req *http.Request) error {
	set, err := readSettings(access.Egress[gitProxy])
	if err != nil {
		return refuse("%v", err)
	}
	m := gitPathRE.FindStringSubmatch(req.URL.Path)
	if m == nil {
		return refuse("%s is not a git smart HTTP path", req.URL.Path)
	}
	repo, op := m[1]+"/"+m[2], m[3]
	own := inRepos(access.Repos, repo)
	if !own && !p.repoAllowed(repo) {
		return refuse("repository %s is not allowed", repo)
	}
	pushes := append(slices.Clone(access.Push), set.push...)
	mayPush := slices.ContainsFunc(pushes, func(r core.PushRef) bool { return r.Valid() && strings.EqualFold(r.Repo, repo) })
	// outside the workspace, a fetch needs read; a push needs its push entry
	pushing := op == "git-receive-pack" || req.URL.Query().Get("service") == "git-receive-pack"
	if !own && !pushing && !inRepos(set.read, repo) {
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
	tok, err := p.token(ctx)
	if err != nil {
		return fmt.Errorf("github: token: %w: %w", cp.ErrScript, err)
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

// actionsProxyImpl is the CP side of github-actions: the read-only paths of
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
func (p *actionsProxyImpl) Prepare(ctx context.Context, _ string, access core.SandboxAccess, req *http.Request) error {
	repo, _ := access.Egress[ActionsProxy]["repo"].(string)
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
func (p *scriptClientImpl) Prepare(ctx context.Context, _ string, _ core.SandboxAccess, req *http.Request) error {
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
	tok := tokens.Token
	return map[string]cp.Proxy{
		gitProxy:     &gitProxyImpl{repos: repos, token: tok, base: git},
		ActionsProxy: &actionsProxyImpl{repos: repos, token: tok, base: api},
	}, nil
}
