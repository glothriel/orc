package worker

import (
	"bufio"
	"bytes"
	"context"
	"crypto/subtle"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"orc/internal/core"
)

// The paths inside a sandbox where the sandbox CA is installed: the
// certificate alone (ORC_CA_CERT) and the CA bundle, the public CAs plus the
// sandbox CA (ORC_CA_BUNDLE).
const (
	caCertPath   = "/etc/orc/ca.crt"
	caBundlePath = "/etc/orc/ca-bundle.crt"
	// noProxy covers the tool server.
	noProxy = "127.0.0.1,localhost,::1"
)

// installCAScript writes the CA certificate (stdin) into the sandbox: the
// system store through update-ca-certificates, and the CA bundle file.
const installCAScript = `set -e
mkdir -p /etc/orc /usr/local/share/ca-certificates
cat > ` + caCertPath + `
cp ` + caCertPath + ` /usr/local/share/ca-certificates/orc-sandbox-ca.crt
update-ca-certificates --fresh >/dev/null
cat /etc/ssl/certs/ca-certificates.crt ` + caCertPath + ` > ` + caBundlePath + `
`

const (
	connectTimeout   = 30 * time.Second
	handshakeTimeout = 30 * time.Second
)

// entrance is the HTTP CONNECT entrance of a sandbox (the gateway
// core.Entrance). A token as proxy password says who asks: a job's token or
// the sandbox's daemon token. A CONNECT to a host a granted proxy claims is
// decrypted with the sandbox CA and every request goes through the tunnel;
// any other CONNECT is a raw tunnel through the blocked-address dialer.
type entrance struct {
	sb          *gatewaySandbox
	tunnel      core.EgressTunnel
	dialer      Dialer
	logger      *slog.Logger
	daemonToken string
	// hosts maps a claimed host to its proxy; daemon holds the proxies the
	// daemon token may use.
	hosts  map[string]string
	daemon map[string]bool
	ca     atomic.Pointer[sandboxCA]

	mu    sync.Mutex
	conns map[net.Conn]struct{}
}

func (d GatewayDriver) setupEntrance(ctx context.Context, s *gatewaySandbox, daemonToken string, all []Proxy, install bool, logger *slog.Logger) error {
	if daemonToken == "" {
		var err error
		if daemonToken, err = newToken(); err != nil {
			return err
		}
	}
	e := &entrance{sb: s, tunnel: d.Tunnel, dialer: d.Dialer, logger: logger, daemonToken: daemonToken,
		hosts: map[string]string{}, daemon: map[string]bool{}, conns: map[net.Conn]struct{}{}}
	for _, p := range all {
		for _, h := range p.Hosts {
			e.hosts[h] = p.Name
		}
		e.daemon[p.Name] = p.Daemon
	}
	s.entrance = e
	ca, err := newSandboxCA()
	if err != nil {
		return err
	}
	if install {
		if err := e.install(ctx, ca); err != nil {
			return err
		}
	}
	e.ca.Store(ca)
	return nil
}

// install puts the certificate of ca into the sandbox.
func (e *entrance) install(ctx context.Context, ca *sandboxCA) error {
	var out bytes.Buffer
	code, err := e.sb.inner.Exec(ctx, core.SandboxExec{Args: []string{"sudo", "-n", "sh", "-c", installCAScript}, Stdin: bytes.NewReader(ca.Certificate()), Stdout: &out, Stderr: &out})
	if err != nil {
		return fmt.Errorf("install the sandbox CA: %w", err)
	}
	if code != 0 {
		return fmt.Errorf("install the sandbox CA: exit code %d: %s", code, strings.TrimSpace(outputTail(out.String())))
	}
	return nil
}

// renewCA makes a new CA and installs it; the old one is dropped.
func (e *entrance) renewCA(ctx context.Context) error {
	ca, err := newSandboxCA()
	if err != nil {
		return err
	}
	if err := e.install(ctx, ca); err != nil {
		return err
	}
	e.ca.Store(ca)
	return nil
}

// serveEntrance serves the entrance on lis until Destroy.
func (s *gatewaySandbox) serveEntrance(lis net.Listener, logger *slog.Logger) {
	srv := &http.Server{Handler: s.entrance, ReadHeaderTimeout: connectTimeout}
	s.servers = append(s.servers, srv)
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		if err := srv.Serve(lis); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Warn("sandbox entrance", "error", err)
		}
	}()
}

// proxyURL is the value of HTTPS_PROXY for a job's token.
func (e *entrance) proxyURL(token string) string {
	return "http://orc:" + token + "@" + e.sb.entranceAddr
}

// env are the variables that make a tool use the entrance and trust the
// sandbox CA.
func (e *entrance) env(token string) map[string]string {
	proxy := e.proxyURL(token)
	env := map[string]string{
		"HTTPS_PROXY": proxy, "https_proxy": proxy,
		"NO_PROXY": noProxy, "no_proxy": noProxy,
		"NODE_USE_ENV_PROXY": "1",
		"ORC_CA_BUNDLE":      caBundlePath,
		"ORC_CA_CERT":        caCertPath,
	}
	for _, k := range []string{"SSL_CERT_FILE", "NODE_EXTRA_CA_CERTS", "REQUESTS_CA_BUNDLE", "CURL_CA_BUNDLE", "GIT_SSL_CAINFO", "CARGO_HTTP_CAINFO"} {
		env[k] = caBundlePath
	}
	return env
}

func (e *entrance) track(c net.Conn) func() {
	e.mu.Lock()
	e.conns[c] = struct{}{}
	e.mu.Unlock()
	return func() {
		e.mu.Lock()
		delete(e.conns, c)
		e.mu.Unlock()
	}
}

// closeConns closes the tunnels still open (the sandbox is destroyed).
func (e *entrance) closeConns() {
	e.mu.Lock()
	defer e.mu.Unlock()
	for c := range e.conns {
		_ = c.Close()
	}
}

// who is the caller of a CONNECT: a job (access is its grant) or the daemon.
type who struct {
	token  string
	daemon bool
	access core.JobGrant
}

// identify reads the token from the proxy credentials.
func (e *entrance) identify(r *http.Request) (who, bool) {
	auth, ok := strings.CutPrefix(r.Header.Get("Proxy-Authorization"), "Basic ")
	if !ok {
		return who{}, false
	}
	raw, err := base64.StdEncoding.DecodeString(auth)
	if err != nil {
		return who{}, false
	}
	_, token, _ := strings.Cut(string(raw), ":")
	return e.identifyToken(token)
}

// identifyToken resolves a token now: a revoked one no longer resolves.
func (e *entrance) identifyToken(token string) (who, bool) {
	if token == "" {
		return who{}, false
	}
	if a, ok := e.sb.access(token); ok {
		return who{token: token, access: a}, true
	}
	if subtle.ConstantTimeCompare([]byte(token), []byte(e.daemonToken)) == 1 {
		return who{token: token, daemon: true}, true
	}
	return who{}, false
}

// route decides how a CONNECT to host is served: the claiming proxy and the
// access to send with it when the connection is decrypted ("" proxy: raw).
func (e *entrance) route(host string, id who) (string, core.JobGrant) {
	proxy, claimed := e.hosts[host]
	if !claimed {
		return "", core.JobGrant{}
	}
	if id.daemon {
		// no job, push, repositories or settings; only for hosts a running
		// job is granted
		if !e.daemon[proxy] || !e.sb.grantedToJob(proxy) {
			return "", core.JobGrant{}
		}
		return proxy, core.JobGrant{Access: map[string]map[string]any{proxy: {}}}
	}
	if !id.access.Grants(proxy) {
		return "", core.JobGrant{}
	}
	return proxy, id.access
}

func (e *entrance) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodConnect {
		w.Header().Set("Proxy-Authenticate", `Basic realm="orc"`)
		if _, ok := e.identify(r); !ok {
			http.Error(w, "orc sandbox entrance: missing or wrong token", http.StatusProxyAuthRequired)
			return
		}
		http.Error(w, "orc sandbox entrance: only CONNECT is served", http.StatusMethodNotAllowed)
		return
	}
	id, ok := e.identify(r)
	if !ok {
		w.Header().Set("Proxy-Authenticate", `Basic realm="orc"`)
		http.Error(w, "orc sandbox entrance: missing or wrong token", http.StatusProxyAuthRequired)
		return
	}
	host, port, err := net.SplitHostPort(r.Host)
	if err != nil || host == "" {
		http.Error(w, "orc sandbox entrance: CONNECT needs host:port", http.StatusBadRequest)
		return
	}
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	proxy := ""
	if port == "443" {
		proxy, _ = e.route(host, id)
	}
	if proxy == "" {
		e.rawTunnel(w, host, port)
		return
	}
	cfg, err := e.ca.Load().LeafConfig(host)
	if err != nil {
		http.Error(w, "orc sandbox entrance: "+err.Error(), http.StatusInternalServerError)
		return
	}
	conn, ok := hijack(w)
	if !ok {
		return
	}
	defer e.track(conn)()
	if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		_ = conn.Close()
		return
	}
	e.serveDecrypted(conn, cfg, host, proxy, id.token)
}

// hijack takes the connection of w; bytes the client already sent stay
// readable from the returned conn.
func hijack(w http.ResponseWriter) (net.Conn, bool) {
	conn, rw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		http.Error(w, "orc sandbox entrance: cannot take the connection", http.StatusInternalServerError)
		return nil, false
	}
	return &bufConn{Conn: conn, r: rw.Reader}, true
}

type bufConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *bufConn) Read(p []byte) (int, error) { return c.r.Read(p) } //nolint:wrapcheck // a connection

// CloseWrite half-closes the connection when it can.
func (c *bufConn) CloseWrite() error {
	if cw, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite() //nolint:wrapcheck // a connection
	}
	return c.Close() //nolint:wrapcheck // a connection
}

// rawTunnel connects to host:port through the dialer and copies bytes both
// ways without looking at them. A blocked address is a 403 on the CONNECT.
func (e *entrance) rawTunnel(w http.ResponseWriter, host, port string) {
	ctx, cancel := context.WithTimeout(context.Background(), connectTimeout)
	up, err := e.dialer.DialContext(ctx, "tcp", net.JoinHostPort(host, port))
	cancel()
	if err != nil {
		if errors.Is(err, ErrBlockedAddress) {
			http.Error(w, "orc sandbox entrance: "+err.Error(), http.StatusForbidden)
			return
		}
		e.logger.Warn("tunnel", "host", host, "error", err)
		http.Error(w, "orc sandbox entrance: cannot reach "+host, http.StatusBadGateway)
		return
	}
	conn, ok := hijack(w)
	if !ok {
		_ = up.Close()
		return
	}
	defer e.track(conn)()
	defer e.track(up)()
	if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		_ = conn.Close()
		_ = up.Close()
		return
	}
	done := make(chan struct{}, 2)
	pipe := func(dst, src net.Conn) {
		_, _ = io.Copy(dst, src)
		if cw, ok := dst.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		} else {
			_ = dst.Close()
		}
		done <- struct{}{}
	}
	go pipe(up, conn)
	go pipe(conn, up)
	<-done
	<-done
	_ = conn.Close()
	_ = up.Close()
}

// serveDecrypted terminates TLS with a certificate of the sandbox CA and
// sends each request through the tunnel.
func (e *entrance) serveDecrypted(conn net.Conn, cfg *tls.Config, host, proxy, token string) {
	tconn := tls.Server(conn, cfg)
	ctx, cancel := context.WithTimeout(context.Background(), handshakeTimeout)
	err := tconn.HandshakeContext(ctx)
	cancel()
	if err != nil {
		_ = conn.Close()
		return
	}
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !sameHost(r.Host, host) {
			http.Error(w, "orc sandbox entrance: the Host "+r.Host+" is not the CONNECT host "+host, http.StatusMisdirectedRequest)
			return
		}
		// the grant is read again per request: after Revoke (or when the
		// daemon's host is no longer granted to a running job) nothing more
		// is served on this connection
		id, ok := e.identifyToken(token)
		var now string
		var access core.JobGrant
		if ok {
			now, access = e.route(host, id)
		}
		if now != proxy {
			w.Header().Set("Connection", "close")
			http.Error(w, "orc sandbox entrance: the grant is revoked", http.StatusProxyAuthRequired)
			return
		}
		forward(w, r, e.tunnel, proxy, host, access, e.logger.With("host", host))
	})
	srv := &http.Server{Handler: h, ReadHeaderTimeout: connectTimeout, ErrorLog: slog.NewLogLogger(slog.DiscardHandler, slog.LevelError)}
	_ = srv.Serve(newOneConn(tconn))
}

// sameHost reports whether a Host header names host (port 443 allowed).
func sameHost(header, host string) bool {
	h := strings.ToLower(header)
	if hh, port, err := net.SplitHostPort(h); err == nil && port == "443" {
		h = hh
	}
	return strings.TrimSuffix(h, ".") == host
}

// oneConn is a listener that yields one connection; Accept then blocks until
// that connection is closed, so Serve returns when it ends.
type oneConn struct {
	conn net.Conn
	once sync.Once
	done chan struct{}
	sent atomic.Bool
}

func newOneConn(c net.Conn) *oneConn {
	l := &oneConn{done: make(chan struct{})}
	l.conn = &notifyConn{Conn: c, closed: func() { l.once.Do(func() { close(l.done) }) }}
	return l
}

func (l *oneConn) Accept() (net.Conn, error) {
	if l.sent.CompareAndSwap(false, true) {
		return l.conn, nil
	}
	<-l.done
	return nil, net.ErrClosed
}

func (l *oneConn) Close() error {
	l.once.Do(func() { close(l.done) })
	return nil
}

func (l *oneConn) Addr() net.Addr { return l.conn.LocalAddr() }

type notifyConn struct {
	net.Conn
	closed func()
}

func (c *notifyConn) Close() error {
	defer c.closed()
	return c.Conn.Close() //nolint:wrapcheck // a connection
}
