package cp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"orc/internal/core"
)

// Proxy is an outside service edges reach through the CP's egress.
type Proxy interface {
	// Prepare checks a request of the edge, made within access, and
	// points it at the upstream with the CP's credentials. An error refuses
	// the request (403).
	Prepare(ctx context.Context, edgeID string, access core.SandboxAccess, req *http.Request) error
}

// ErrRefused marks a request an upstream does not allow.
var ErrRefused = errors.New("refused")

// Egress is the CP's core.EgressHandler: it sends edge requests on to the
// upstream named by the proxy.
type Egress struct {
	proxies map[string]Proxy
	client  *http.Client
	logger  *slog.Logger
}

var _ core.EgressHandler = (*Egress)(nil)

// NewEgress returns the handler of the proxies; client nil means a
// client that leaves compression and redirects to the edge's caller.
func NewEgress(proxies map[string]Proxy, client *http.Client, logger *slog.Logger) *Egress {
	if client == nil {
		client = &http.Client{
			Transport:     &http.Transport{Proxy: http.ProxyFromEnvironment, DisableCompression: true, ForceAttemptHTTP2: true},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &Egress{proxies: proxies, client: client, logger: logger}
}

// hopHeaders are the headers of one connection, never forwarded; the
// credential headers are the edge's (the sandbox's token), replaced by
// the upstream's.
var hopHeaders = []string{ //nolint:gochecknoglobals // constant list
	"Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization", "Proxy-Connection",
	"Te", "Trailer", "Transfer-Encoding", "Upgrade",
	"Authorization", "X-Api-Key",
}

// Egress sends the request to the proxy's upstream. Refusals and
// upstream failures are responses (403, 404, 502) so the caller sees why.
func (e *Egress) Egress(ctx context.Context, edgeID, proxy string, access core.SandboxAccess, req *http.Request) (*http.Response, error) {
	up, ok := e.proxies[proxy]
	if !ok {
		return textResponse(http.StatusNotFound, fmt.Sprintf("orc egress: no proxy %q\n", proxy)), nil
	}
	for _, h := range hopHeaders {
		req.Header.Del(h)
	}
	req.RequestURI = ""
	if err := up.Prepare(ctx, edgeID, access, req); err != nil {
		if errors.Is(err, ErrScript) && !errors.Is(err, ErrRefused) {
			e.logger.Warn("egress script failed", "edge", edgeID, "job", access.Job, "egress", slices.Sorted(maps.Keys(access.Egress)), "proxy", proxy, "method", req.Method, "path", req.URL.Path, "error", err)
			return textResponse(http.StatusBadGateway, fmt.Sprintf("orc egress: %v\n", err)), nil
		}
		e.logger.Warn("egress refused", "edge", edgeID, "job", access.Job, "egress", slices.Sorted(maps.Keys(access.Egress)), "proxy", proxy, "method", req.Method, "path", req.URL.Path, "error", err)
		return textResponse(http.StatusForbidden, fmt.Sprintf("orc egress: %v\n", err)), nil
	}
	resp, err := e.client.Do(req.WithContext(ctx))
	if err != nil {
		e.logger.Warn("egress upstream", "edge", edgeID, "proxy", proxy, "error", err)
		return textResponse(http.StatusBadGateway, fmt.Sprintf("orc egress: %s: upstream failed\n", proxy)), nil
	}
	e.logger.Debug("egress", "edge", edgeID, "job", access.Job, "egress", slices.Sorted(maps.Keys(access.Egress)), "proxy", proxy, "method", req.Method, "path", req.URL.Path, "status", resp.StatusCode)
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

// maxPushCommands bounds the ref update commands read from a push.
const maxPushCommands = 1000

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
