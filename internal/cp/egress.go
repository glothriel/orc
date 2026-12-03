package cp

import (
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
	"strings"

	"orc/internal/core"
)

// Upstream is an outside service edges reach through the CP's egress.
type Upstream interface {
	// Prepare checks a request of the edge and points it at the service
	// with the CP's credentials. An error refuses the request (403).
	Prepare(ctx context.Context, edgeID string, req *http.Request) error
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
func (e *Egress) Egress(ctx context.Context, edgeID, service string, req *http.Request) (*http.Response, error) {
	up, ok := e.upstreams[service]
	if !ok {
		return textResponse(http.StatusNotFound, fmt.Sprintf("orc egress: no service %q\n", service)), nil
	}
	for _, h := range hopHeaders {
		req.Header.Del(h)
	}
	req.RequestURI = ""
	if err := up.Prepare(ctx, edgeID, req); err != nil {
		e.logger.Warn("egress refused", "edge", edgeID, "service", service, "method", req.Method, "path", req.URL.Path, "error", err)
		return textResponse(http.StatusForbidden, fmt.Sprintf("orc egress: %v\n", err)), nil
	}
	resp, err := e.client.Do(req.WithContext(ctx))
	if err != nil {
		e.logger.Warn("egress upstream", "edge", edgeID, "service", service, "error", err)
		return textResponse(http.StatusBadGateway, fmt.Sprintf("orc egress: %s: upstream failed\n", service)), nil
	}
	e.logger.Debug("egress", "edge", edgeID, "service", service, "method", req.Method, "path", req.URL.Path, "status", resp.StatusCode)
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
func (u HTTPUpstream) Prepare(ctx context.Context, _ string, req *http.Request) error {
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
// of the allowed repositories, with a token as basic auth.
type GitUpstream struct {
	Base *url.URL
	// Token is an access token of the host (GitHub: a personal access
	// token or an App installation token).
	Token Credential
	// Repos are the allowed repositories: owner/name or owner/* .
	Repos []string
}

// Prepare checks the repository and endpoint and sets basic auth.
func (u GitUpstream) Prepare(ctx context.Context, _ string, req *http.Request) error {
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
	default:
		if req.Method != http.MethodPost {
			return fmt.Errorf("%w: %s %s", ErrRefused, req.Method, req.URL.Path)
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
