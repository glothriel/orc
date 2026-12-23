package cp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"orc/internal/core"
	"orc/internal/retry"
)

// Proxy is an outside service workers reach through the CP's egress.
type Proxy interface {
	// Prepare checks a request of the worker, made within access, and
	// points it at the upstream with the CP's credentials. An error refuses
	// the request (403).
	Prepare(ctx context.Context, workerID string, access core.JobGrant, req *http.Request) error
}

// ErrRefused marks a request an upstream does not allow.
var ErrRefused = errors.New("refused")

// Egress is the CP's core.EgressHandler: it sends worker requests on to the
// upstream named by the proxy.
type Egress struct {
	proxies map[string]Proxy
	tools   *toolGate
	client  *http.Client
	logger  *slog.Logger
}

var _ core.EgressHandler = (*Egress)(nil)

// NewEgress returns the handler of the proxies; client nil means a
// client that leaves compression and redirects to the worker's caller.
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
// credential headers are the worker's (the sandbox's token), replaced by
// the upstream's.
var hopHeaders = []string{ //nolint:gochecknoglobals // constant list
	"Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization", "Proxy-Connection",
	"Te", "Trailer", "Transfer-Encoding", "Upgrade",
	"Authorization", "X-Api-Key",
}

// Egress sends the request to the proxy's upstream. Refusals and
// upstream failures are responses (403, 404, 502) so the caller sees why.
func (e *Egress) Egress(ctx context.Context, workerID, proxy string, access core.JobGrant, req *http.Request) (*http.Response, error) {
	if access.Tool != "" {
		if err := e.tools.check(ctx, workerID, proxy, access); err != nil {
			e.logger.Warn("egress refused", "worker", workerID, "job", access.Job, "tool", access.Tool, "proxy", proxy, "method", req.Method, "path", req.URL.Path, "error", err)
			return textResponse(http.StatusForbidden, fmt.Sprintf("orc egress: %v\n", err)), nil
		}
	}
	up, ok := e.proxies[proxy]
	if !ok {
		return textResponse(http.StatusNotFound, fmt.Sprintf("orc egress: no proxy %q\n", proxy)), nil
	}
	for _, h := range hopHeaders {
		req.Header.Del(h)
	}
	req.RequestURI = ""
	if req.URL.Host != "" {
		req.Host = req.URL.Host
	}
	if err := CheckPath(req.URL); err != nil {
		e.logger.Warn("egress refused", "worker", workerID, "job", access.Job, "proxy", proxy, "method", req.Method, "path", req.URL.Path, "error", err)
		return textResponse(http.StatusForbidden, fmt.Sprintf("orc egress: %v\n", err)), nil
	}
	if err := up.Prepare(ctx, workerID, access, req); err != nil {
		if errors.Is(err, ErrScript) && !errors.Is(err, ErrRefused) {
			e.logger.Warn("egress script failed", "worker", workerID, "job", access.Job, "access", slices.Sorted(maps.Keys(access.Access)), "proxy", proxy, "method", req.Method, "path", req.URL.Path, "error", err)
			return textResponse(http.StatusBadGateway, fmt.Sprintf("orc egress: %v\n", err)), nil
		}
		e.logger.Warn("egress refused", "worker", workerID, "job", access.Job, "access", slices.Sorted(maps.Keys(access.Access)), "proxy", proxy, "method", req.Method, "path", req.URL.Path, "error", err)
		return textResponse(http.StatusForbidden, fmt.Sprintf("orc egress: %v\n", err)), nil
	}
	cleanup, err := repeatableBody(req)
	if err != nil {
		e.logger.Warn("egress body", "worker", workerID, "proxy", proxy, "error", err)
		return textResponse(http.StatusBadGateway, fmt.Sprintf("orc egress: %s: request body failed\n", proxy)), nil
	}
	resp := e.send(ctx, workerID, proxy, access, up, req)
	if resp.Body == nil {
		cleanup()
		return resp, nil
	}
	resp.Body = cleanupBody{ReadCloser: resp.Body, cleanup: cleanup}
	return resp, nil
}

// RetryProxy is an optional interface of a Proxy that lets the egress
// handler repeat its requests safely and tell the worker when to try again.
// A proxy that implements it gets the 503 signal: after the retries a
// transient failure is a 503 with Retry-After, and an upstream 502/503/504 on
// a request that is not repeatable is a 502.
type RetryProxy interface {
	Proxy
	// Repeatable reports whether the request may be sent again after the
	// upstream answered 502, 503 or 504. GET and HEAD always may.
	Repeatable(req *http.Request) bool
	// RateLimited reports whether the response is a rate limit that is waited
	// out, besides every 429.
	RateLimited(resp *http.Response) bool
}

// retryReason names why an attempt is repeated.
type retryReason string

// outcome is the classification of one attempt.
type outcome struct {
	reason     retryReason // empty: not transient
	repeatable bool        // a repeated attempt is allowed
	wait       time.Duration
	hasWait    bool
}

// send makes the attempts and returns the response for the worker.
func (e *Egress) send(ctx context.Context, workerID, proxy string, access core.JobGrant, up Proxy, req *http.Request) *http.Response {
	policy := retry.ProxyPolicy()
	rp, signal := up.(RetryProxy)
	var waited time.Duration
	for attempt := 1; ; attempt++ {
		r := req.Clone(ctx)
		if req.GetBody != nil {
			body, err := req.GetBody()
			if err != nil {
				e.logger.Warn("egress body", "worker", workerID, "proxy", proxy, "error", err)
				return textResponse(http.StatusBadGateway, fmt.Sprintf("orc egress: %s: request body failed\n", proxy))
			}
			r.Body = body
		}
		resp, err := e.client.Do(r)
		var oc outcome
		switch {
		case err != nil:
			if ctx.Err() == nil && transientError(err) {
				oc = outcome{reason: "connection lost", repeatable: true}
			}
			e.logger.Warn("egress upstream", "worker", workerID, "proxy", proxy, "attempt", attempt, "error", err)
		default:
			oc = classifyResponse(rp, signal, req, resp)
			e.logger.Debug("egress", "worker", workerID, "job", access.Job, "access", slices.Sorted(maps.Keys(access.Access)), "proxy", proxy, "method", req.Method, "path", req.URL.Path, "status", resp.StatusCode, "attempt", attempt)
		}
		if oc.reason == "" || ctx.Err() != nil {
			return e.finish(proxy, signal, resp, err, oc)
		}
		if oc.repeatable && attempt < policy.Attempts {
			wait := policy.Backoff(attempt + 1)
			if oc.hasWait {
				wait = oc.wait
			}
			if waited+wait <= retry.MaxRetryAfter {
				if resp != nil {
					_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
					_ = resp.Body.Close()
				}
				e.logger.Warn("egress retry", "worker", workerID, "proxy", proxy, "reason", string(oc.reason), "attempt", attempt+1)
				if !retry.Sleep(ctx, wait) {
					return textResponse(http.StatusBadGateway, fmt.Sprintf("orc egress: %s: %v\n", proxy, ctx.Err()))
				}
				waited += wait
				continue
			}
		}
		return e.finish(proxy, signal, resp, err, oc)
	}
}

// finish makes the final response of a request that is not repeated.
func (e *Egress) finish(proxy string, signal bool, resp *http.Response, err error, oc outcome) *http.Response {
	if err != nil {
		if signal && oc.reason != "" {
			return unavailable(proxy, 1)
		}
		return textResponse(http.StatusBadGateway, fmt.Sprintf("orc egress: %s: upstream failed\n", proxy))
	}
	if !signal || oc.reason == "" {
		return resp
	}
	after := 1
	if oc.hasWait {
		after = max(1, int((oc.wait+time.Second-1)/time.Second))
	}
	drain := func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}
	if !oc.repeatable {
		drain()
		return textResponse(http.StatusBadGateway, fmt.Sprintf("orc egress: %s: upstream answered %d\n", proxy, resp.StatusCode))
	}
	drain()
	return unavailable(proxy, after)
}

func unavailable(proxy string, after int) *http.Response {
	r := textResponse(http.StatusServiceUnavailable, fmt.Sprintf("orc egress: %s: upstream unavailable, retry later\n", proxy))
	r.Header.Set("Retry-After", strconv.Itoa(after))
	return r
}

func isGatewayStatus(code int) bool {
	return code == http.StatusBadGateway || code == http.StatusServiceUnavailable || code == http.StatusGatewayTimeout
}

// classifyResponse says whether a response is a transient failure and
// whether it may be repeated.
func classifyResponse(rp RetryProxy, signal bool, req *http.Request, resp *http.Response) outcome {
	rateLimited := resp.StatusCode == http.StatusTooManyRequests || signal && rp.RateLimited(resp)
	if rateLimited {
		oc := outcome{reason: retryReason(fmt.Sprintf("rate limited (%d)", resp.StatusCode)), repeatable: true}
		oc.wait, oc.hasWait = retry.ParseRetryAfter(resp.Header.Get("Retry-After"), time.Now())
		return oc
	}
	if isGatewayStatus(resp.StatusCode) {
		oc := outcome{reason: retryReason(fmt.Sprintf("upstream %d", resp.StatusCode))}
		oc.repeatable = req.Method == http.MethodGet || req.Method == http.MethodHead || signal && rp.Repeatable(req)
		return oc
	}
	return outcome{}
}

// transientError reports whether the upstream did not process the request:
// a refused stream, a GOAWAY, a connection lost or reset, a failed dial.
func transientError(err error) bool {
	if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNREFUSED) {
		return true
	}
	var op *net.OpError
	if errors.As(err, &op) && op.Op == "dial" {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "REFUSED_STREAM") || strings.Contains(msg, "GOAWAY") ||
		strings.Contains(msg, "connection reset") || strings.Contains(msg, "server closed idle connection")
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

// Target points req at base: base's scheme and host, base's path
// followed by the request's.
func Target(base *url.URL, req *http.Request) {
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

// CheckPath refuses a request path with a ".." segment, in any
// percent-encoding (%2e%2e, ..%2f): a proxy's path check, and an upstream
// that normalizes paths, would disagree about where it points. Egress runs it
// before every proxy's Prepare.
func CheckPath(u *url.URL) error {
	for _, p := range []string{u.Path, u.EscapedPath(), u.RawPath} {
		// Decode until stable, so %252e%252e is caught too.
		for range 3 {
			d, err := url.PathUnescape(p)
			if err != nil || d == p {
				break
			}
			p = d
		}
		for _, seg := range strings.FieldsFunc(p, func(r rune) bool { return r == '/' || r == '\\' }) {
			if seg == ".." {
				return fmt.Errorf("%w: the path has a .. segment", ErrRefused)
			}
		}
	}
	return nil
}
