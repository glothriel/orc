package cp

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"orc/internal/core"
)

// Upstream is an outside service edges reach through the CP's egress.
type Upstream interface {
	// Prepare checks a request of the edge, made within access, and
	// points it at the service with the CP's credentials. An error refuses
	// the request (403).
	Prepare(ctx context.Context, edgeID string, access core.SandboxAccess, req *http.Request) error
}

// ErrRefused marks a request an upstream does not allow.
var ErrRefused = errors.New("refused")

// Egress is the CP's core.EgressHandler: it sends edge requests on to the
// upstream named by the service.
type Egress struct {
	upstreams map[string]Upstream
	client    *http.Client
	logger    *slog.Logger
}

var _ core.EgressHandler = (*Egress)(nil)

// NewEgress returns the handler of the upstreams; client nil means a
// client that leaves compression and redirects to the edge's caller.
func NewEgress(upstreams map[string]Upstream, client *http.Client, logger *slog.Logger) *Egress {
	if client == nil {
		client = &http.Client{
			Transport:     &http.Transport{Proxy: http.ProxyFromEnvironment, DisableCompression: true, ForceAttemptHTTP2: true},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &Egress{upstreams: upstreams, client: client, logger: logger}
}

// hopHeaders are the headers of one connection, never forwarded; the
// credential headers are the edge's (the sandbox's token), replaced by
// the upstream's.
var hopHeaders = []string{ //nolint:gochecknoglobals // constant list
	"Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization", "Proxy-Connection",
	"Te", "Trailer", "Transfer-Encoding", "Upgrade",
	"Authorization", "X-Api-Key",
}

// Egress sends the request to the service's upstream. Refusals and
// upstream failures are responses (403, 404, 502) so the caller sees why.
func (e *Egress) Egress(ctx context.Context, edgeID, service string, access core.SandboxAccess, req *http.Request) (*http.Response, error) {
	up, ok := e.upstreams[service]
	if !ok {
		return textResponse(http.StatusNotFound, fmt.Sprintf("orc egress: no service %q\n", service)), nil
	}
	for _, h := range hopHeaders {
		req.Header.Del(h)
	}
	req.RequestURI = ""
	if err := up.Prepare(ctx, edgeID, access, req); err != nil {
		if errors.Is(err, ErrScript) && !errors.Is(err, ErrRefused) {
			e.logger.Warn("egress script failed", "edge", edgeID, "job", access.Job, "service", service, "method", req.Method, "path", req.URL.Path, "error", err)
			return textResponse(http.StatusBadGateway, fmt.Sprintf("orc egress: %v\n", err)), nil
		}
		e.logger.Warn("egress refused", "edge", edgeID, "job", access.Job, "service", service, "method", req.Method, "path", req.URL.Path, "error", err)
		return textResponse(http.StatusForbidden, fmt.Sprintf("orc egress: %v\n", err)), nil
	}
	resp, err := e.client.Do(req.WithContext(ctx))
	if err != nil {
		e.logger.Warn("egress upstream", "edge", edgeID, "service", service, "error", err)
		return textResponse(http.StatusBadGateway, fmt.Sprintf("orc egress: %s: upstream failed\n", service)), nil
	}
	e.logger.Debug("egress", "edge", edgeID, "job", access.Job, "service", service, "method", req.Method, "path", req.URL.Path, "status", resp.StatusCode)
	return resp, nil
}

func textResponse(code int, msg string) *http.Response {
	return &http.Response{
		Status: fmt.Sprintf("%d %s", code, http.StatusText(code)), StatusCode: code,
		Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header:        http.Header{"Content-Type": {"text/plain; charset=utf-8"}},
		Body:          io.NopCloser(strings.NewReader(msg)),
		ContentLength: int64(len(msg)),
	}
}

// target points req at base: base's scheme and host, base's path
// followed by the request's.
func target(base *url.URL, req *http.Request) {
	req.URL.Scheme, req.URL.Host = base.Scheme, base.Host
	req.URL.Path = strings.TrimSuffix(base.Path, "/") + req.URL.Path
	req.URL.RawPath = ""
	req.Host = base.Host
}

// Credential gives the value of a credential header.
type Credential func(ctx context.Context) (string, error)

// HTTPUpstream is an HTTP API with one credential header (an API key or
// a bearer token) and optional fixed headers.
type HTTPUpstream struct {
	Base   *url.URL
	Header string
	// Prefix goes before the credential ("Bearer ").
	Prefix     string
	Credential Credential
	// Headers are added to every request (for example anthropic-beta).
	Headers map[string]string
}

// Prepare sets the credential.
func (u HTTPUpstream) Prepare(ctx context.Context, _ string, _ core.SandboxAccess, req *http.Request) error {
	v, err := u.Credential(ctx)
	if err != nil {
		return fmt.Errorf("credential: %w", err)
	}
	target(u.Base, req)
	req.Header.Set(u.Header, u.Prefix+v)
	for k, x := range u.Headers {
		req.Header.Add(k, x)
	}
	return nil
}

// gitPath is a smart HTTP request of a repository: owner/name(.git)?
// and the endpoint.
var gitPath = regexp.MustCompile(`^/([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+?)(?:\.git)?/(info/refs|git-upload-pack|git-receive-pack)$`)

// GitUpstream is git over smart HTTP (GitHub): only the three endpoints
// of the allowed repositories, with a token as basic auth. Fetching needs
// nothing more; a push (receive-pack) only updates branches that both
// the request's access and PushBranches allow.
type GitUpstream struct {
	Base *url.URL
	// Token is an access token of the host (GitHub: a personal access
	// token or an App installation token).
	Token Credential
	// Repos are the allowed repositories: owner/name or owner/* .
	Repos []string
	// PushBranches are the branches any push may update, whatever an
	// edge asks: a name, or prefix/* for every branch below prefix/. None:
	// no pushes.
	PushBranches []string
}

// Prepare checks the repository and endpoint and sets basic auth.
func (u GitUpstream) Prepare(ctx context.Context, _ string, access core.SandboxAccess, req *http.Request) error {
	m := gitPath.FindStringSubmatch(req.URL.Path)
	if m == nil {
		return fmt.Errorf("%w: %s is not a git smart HTTP path", ErrRefused, req.URL.Path)
	}
	repo, endpoint := m[1]+"/"+m[2], m[3]
	if !repoAllowed(u.Repos, repo) {
		return fmt.Errorf("%w: repository %s is not allowed", ErrRefused, repo)
	}
	switch endpoint {
	case "info/refs":
		svc := req.URL.Query().Get("service")
		if req.Method != http.MethodGet || (svc != "git-upload-pack" && svc != "git-receive-pack") {
			return fmt.Errorf("%w: %s %s?service=%s", ErrRefused, req.Method, req.URL.Path, svc)
		}
		if svc == "git-receive-pack" && !canPush(access, repo) {
			return fmt.Errorf("%w: push to %s: this access is read only", ErrRefused, repo)
		}
	default:
		if req.Method != http.MethodPost {
			return fmt.Errorf("%w: %s %s", ErrRefused, req.Method, req.URL.Path)
		}
		if endpoint == "git-receive-pack" {
			if err := u.checkPush(access, repo, req); err != nil {
				return err
			}
		}
	}
	token, err := u.Token(ctx)
	if err != nil {
		return fmt.Errorf("git token: %w", err)
	}
	req.URL.Path = "/" + repo + ".git/" + endpoint
	target(u.Base, req)
	req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte("x-access-token:"+token)))
	return nil
}

// actionsPath is the two readable endpoints of GitHub Actions: the jobs
// of a workflow run and the logs of a job.
var actionsPath = regexp.MustCompile(`^/repos/([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+)/actions/(?:runs/[0-9]+/jobs|jobs/[0-9]+/logs)$`)

// ActionsUpstream is the GitHub REST API narrowed to reading the jobs and
// job logs of GitHub workflow runs of the allowed repositories, with the
// CP's token. The logs endpoint answers a redirect to a signed URL; it
// reaches the caller unfollowed, without the token.
type ActionsUpstream struct {
	Base *url.URL
	// Token is the CP's GitHub token.
	Token Credential
	// Repos are the allowed repositories: owner/name or owner/* .
	Repos []string
}

// Prepare checks method, path and repository and sets the token.
func (u ActionsUpstream) Prepare(ctx context.Context, _ string, _ core.SandboxAccess, req *http.Request) error {
	m := actionsPath.FindStringSubmatch(req.URL.Path)
	if req.Method != http.MethodGet || m == nil || m[1] == "." || m[1] == ".." || m[2] == "." || m[2] == ".." {
		return fmt.Errorf("%w: %s %s is not the jobs or logs of a GitHub workflow run", ErrRefused, req.Method, req.URL.Path)
	}
	repo := m[1] + "/" + m[2]
	if !repoAllowed(u.Repos, repo) {
		return fmt.Errorf("%w: repository %s is not allowed", ErrRefused, repo)
	}
	token, err := u.Token(ctx)
	if err != nil {
		return fmt.Errorf("github token: %w", err)
	}
	target(u.Base, req)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	return nil
}

// repoAllowed matches owner/name against owner/name and owner/* entries,
// case-insensitively (GitHub names are).
func repoAllowed(patterns []string, repo string) bool {
	repo = strings.ToLower(repo)
	for _, p := range patterns {
		if ok, _ := path.Match(strings.ToLower(p), repo); ok {
			return true
		}
	}
	return false
}

// canPush: access may push some branch of repo.
func canPush(access core.SandboxAccess, repo string) bool {
	for _, p := range access.Push {
		if strings.EqualFold(p.Repo, repo) {
			return true
		}
	}
	return false
}

// maxPushCommands bounds the ref update commands read from a push.
const maxPushCommands = 1000

// checkPush reads the ref update commands at the start of a receive-pack
// request (pkt-lines "old new ref", up to a flush) and refuses any ref
// that is not a branch both access and PushBranches allow. The body is
// passed on unchanged.
func (u GitUpstream) checkPush(access core.SandboxAccess, repo string, req *http.Request) error {
	if !canPush(access, repo) {
		return fmt.Errorf("%w: push to %s: this access is read only", ErrRefused, repo)
	}
	if enc := req.Header.Get("Content-Encoding"); enc != "" && enc != "identity" {
		return fmt.Errorf("%w: push to %s: Content-Encoding %s", ErrRefused, repo, enc)
	}
	var head bytes.Buffer
	body := req.Body
	refs, err := pushRefs(io.TeeReader(body, &head))
	if err != nil {
		return fmt.Errorf("%w: push to %s: %w", ErrRefused, repo, err)
	}
	for _, ref := range refs {
		branch, ok := strings.CutPrefix(ref, "refs/heads/")
		if !ok {
			return fmt.Errorf("%w: push to %s: %s is not a branch", ErrRefused, repo, ref)
		}
		if !branchAllowed(u.PushBranches, branch) {
			return fmt.Errorf("%w: push to %s: branch %s is not among the CP's push branches", ErrRefused, repo, branch)
		}
		if !slices.ContainsFunc(access.Push, func(p core.PushRef) bool { return strings.EqualFold(p.Repo, repo) && p.Branch == branch }) {
			return fmt.Errorf("%w: push to %s: branch %s is not this access's", ErrRefused, repo, branch)
		}
	}
	req.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(&head, body), body}
	return nil
}

// errBadPush is a receive-pack request that is not a plain list of ref
// updates.
var errBadPush = errors.New("malformed push")

// pushRefs reads the ref update commands of a receive-pack request: the
// refs it updates.
func pushRefs(r io.Reader) ([]string, error) {
	var refs []string
	for range maxPushCommands {
		var size [4]byte
		if _, err := io.ReadFull(r, size[:]); err != nil {
			return nil, fmt.Errorf("%w: %w", errBadPush, err)
		}
		n, err := strconv.ParseUint(string(size[:]), 16, 16)
		if err != nil {
			return nil, fmt.Errorf("%w: pkt-line length %q", errBadPush, size)
		}
		if n == 0 {
			if len(refs) == 0 {
				return nil, fmt.Errorf("%w: no ref updates", errBadPush)
			}
			return refs, nil
		}
		if n <= 4 {
			return nil, fmt.Errorf("%w: pkt-line length %d", errBadPush, n)
		}
		line := make([]byte, n-4)
		if _, err := io.ReadFull(r, line); err != nil {
			return nil, fmt.Errorf("%w: %w", errBadPush, err)
		}
		cmd, _, _ := strings.Cut(strings.TrimSuffix(string(line), "\n"), "\x00")
		if strings.HasPrefix(cmd, "shallow ") {
			continue
		}
		f := strings.Fields(cmd)
		if len(f) != 3 {
			return nil, fmt.Errorf("%w: %q is not a ref update", errBadPush, cmd)
		}
		refs = append(refs, f[2])
	}
	return nil, fmt.Errorf("%w: more than %d ref updates", errBadPush, maxPushCommands)
}

// branchAllowed matches a branch against names and prefix/* entries.
func branchAllowed(patterns []string, branch string) bool {
	for _, p := range patterns {
		if prefix, ok := strings.CutSuffix(p, "*"); ok {
			if strings.HasSuffix(prefix, "/") && len(branch) > len(prefix) && strings.HasPrefix(branch, prefix) {
				return true
			}
		} else if p == branch {
			return true
		}
	}
	return false
}

// PushAllowed reports whether a push of branch to repo is allowed by
// repos (owner/name or owner/* entries) and pushBranches (names and
// prefix/* entries), as GitUpstream decides.
func PushAllowed(repos, pushBranches []string, repo, branch string) bool {
	return repoAllowed(repos, repo) && branchAllowed(pushBranches, branch)
}

// CheckPushBranches validates PushBranches entries: a branch name, or
// prefix/* (never a bare *).
func CheckPushBranches(patterns []string) error {
	for _, p := range patterns {
		prefix, wild := strings.CutSuffix(p, "*")
		if p == "" || strings.Contains(prefix, "*") || (wild && (prefix == "" || prefix == "/" || !strings.HasSuffix(prefix, "/"))) {
			return fmt.Errorf("%w: push branch %q: expected a branch name or prefix/*", core.ErrInvalidInput, p)
		}
	}
	return nil
}
