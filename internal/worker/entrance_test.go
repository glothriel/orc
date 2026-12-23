package worker_test

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/worker"
)

// entranceSandbox is a test driver: its entrance listens on loopback and its
// Exec keeps what the CA install step wrote.
type entranceSandbox struct {
	loopSandbox
	mu2     sync.Mutex
	execs   int
	caPEM   []byte
	exitErr int
}

func (d *entranceSandbox) Create(_ context.Context, spec core.SandboxSpec) (core.Sandbox, error) {
	d.spec = spec
	return d, nil
}

func (d *entranceSandbox) Exec(_ context.Context, spec core.SandboxExec) (int, error) {
	d.mu2.Lock()
	defer d.mu2.Unlock()
	d.execs++
	if spec.Stdin != nil {
		d.caPEM, _ = io.ReadAll(spec.Stdin)
	}
	return d.exitErr, nil
}

func (d *entranceSandbox) pem() []byte {
	d.mu2.Lock()
	defer d.mu2.Unlock()
	return d.caPEM
}

// seenRequest is what the fake tunnel got.
type seenRequest struct {
	proxy  string
	access core.JobGrant
	req    *http.Request
}

type fakeTunnel struct {
	seen chan seenRequest
	// handle answers; nil: "ok"
	handle func(req *http.Request) *http.Response
}

func (t *fakeTunnel) RoundTrip(_ context.Context, proxy string, access core.JobGrant, req *http.Request) (*http.Response, error) {
	t.seen <- seenRequest{proxy: proxy, access: access, req: req}
	if t.handle != nil {
		return t.handle(req), nil
	}
	_, _ = io.Copy(io.Discard, req.Body)
	rec := httptest.NewRecorder()
	_, _ = rec.WriteString("ok")
	return rec.Result(), nil
}

type fixedResolver struct{}

func (fixedResolver) LookupNetIP(_ context.Context, _, _ string) ([]netip.Addr, error) {
	return []netip.Addr{netip.MustParseAddr("203.0.113.5")}, nil
}

type entranceFixture struct {
	t        *testing.T
	drv      *entranceSandbox
	sb       core.GatewaySandbox
	tun      *fakeTunnel
	upstream *httptest.Server
	dials    chan string
}

func newEntranceFixture(t *testing.T) *entranceFixture {
	t.Helper()
	f := &entranceFixture{t: t, drv: &entranceSandbox{}, tun: &fakeTunnel{seen: make(chan seenRequest, 10)}, dials: make(chan string, 10)}
	f.upstream = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "upstream") }))
	t.Cleanup(f.upstream.Close)
	dialer := worker.Dialer{
		Blocked:  []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")},
		Resolver: fixedResolver{},
		Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
			f.dials <- address
			return (&net.Dialer{}).DialContext(ctx, network, f.upstream.Listener.Addr().String())
		},
	}
	sbs := worker.GatewayDriver{Driver: f.drv, Tunnel: f.tun, Entrance: true, Dialer: dialer, Proxies: []worker.Proxy{
		{Name: "priv", Hosts: []string{"private.example"}, Daemon: true},
		{Name: "gh", Hosts: []string{"github.example"}},
		{Name: "plain", Env: nil},
	}}
	sb, err := sbs.Create(context.Background(), core.SandboxSpec{ID: "sb"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = sb.Destroy(context.Background()) })
	f.sb = sb
	return f
}

func (f *entranceFixture) pool() *x509.CertPool {
	pool := x509.NewCertPool()
	require.True(f.t, pool.AppendCertsFromPEM(f.drv.pem()))
	return pool
}

func (f *entranceFixture) client(proxyURL string, pool *x509.CertPool) *http.Client {
	u, err := url.Parse(proxyURL)
	require.NoError(f.t, err)
	return &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(u), TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}}
}

// connect sends a CONNECT to the entrance by hand and returns the status.
func (f *entranceFixture) connect(grant core.SandboxGrant, auth, target string) (int, net.Conn, *bufio.Reader) {
	f.t.Helper()
	u, err := url.Parse(grant.HTTPSProxy)
	require.NoError(f.t, err)
	c, err := net.Dial("tcp", u.Host)
	require.NoError(f.t, err)
	f.t.Cleanup(func() { _ = c.Close() })
	req := "CONNECT " + target + " HTTP/1.1\r\nHost: " + target + "\r\n"
	if auth != "" {
		req += "Proxy-Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte(auth)) + "\r\n"
	}
	_, err = io.WriteString(c, req+"\r\n")
	require.NoError(f.t, err)
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	require.NoError(f.t, err)
	if resp.StatusCode == http.StatusProxyAuthRequired {
		require.NotEmpty(f.t, resp.Header.Get("Proxy-Authenticate"))
	}
	return resp.StatusCode, c, br
}

func TestEntranceDecryptsGrantedHost(t *testing.T) {
	f := newEntranceFixture(t)
	grant, err := f.sb.Grant(withGateways(core.JobGrant{Job: "job/1", Push: []core.PushRef{{Repo: "a/b", Branch: "x"}}}, "priv"))
	require.NoError(t, err)
	require.Equal(t, grant.HTTPSProxy, grant.Env["HTTPS_PROXY"])
	require.Equal(t, grant.HTTPSProxy, grant.Env["https_proxy"])
	require.Contains(t, grant.HTTPSProxy, "orc:"+grant.Token+"@127.0.0.1:")
	require.Equal(t, "/etc/orc/ca-bundle.crt", grant.CABundle)
	for _, k := range []string{"SSL_CERT_FILE", "NODE_EXTRA_CA_CERTS", "REQUESTS_CA_BUNDLE", "CURL_CA_BUNDLE", "GIT_SSL_CAINFO", "CARGO_HTTP_CAINFO", "ORC_CA_BUNDLE"} {
		require.Equal(t, grant.CABundle, grant.Env[k], k)
	}
	require.Equal(t, "/etc/orc/ca.crt", grant.Env["ORC_CA_CERT"])
	require.Equal(t, "1", grant.Env["NODE_USE_ENV_PROXY"])
	require.Equal(t, "127.0.0.1,localhost,::1", grant.Env["NO_PROXY"])
	require.Equal(t, "127.0.0.1,localhost,::1", grant.Env["no_proxy"])
	require.Equal(t, core.EntrancePort, f.drv.spec.Ports[core.Entrance])
	require.Contains(t, f.drv.spec.Gateways, core.Entrance)
	require.NotEmpty(t, f.drv.spec.DaemonToken)

	c := f.client(grant.HTTPSProxy, f.pool())
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://private.example/a/b?x=1", nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer sandbox-secret")
	req.Header.Set("X-Api-Key", "sandbox-secret")
	resp, err := c.Do(req)
	require.NoError(t, err)
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	require.Equal(t, "ok", string(body))
	seen := <-f.tun.seen
	require.Equal(t, "priv", seen.proxy)
	require.Equal(t, "private.example", seen.req.URL.Host)
	require.Equal(t, "/a/b", seen.req.URL.Path)
	require.Equal(t, "x=1", seen.req.URL.RawQuery)
	require.Equal(t, "job/1", seen.access.Job)
	require.Equal(t, []core.PushRef{{Repo: "a/b", Branch: "x"}}, seen.access.Push)
	require.Empty(t, seen.req.Header.Get("Authorization"))
	require.Empty(t, seen.req.Header.Get("X-Api-Key"))
	require.Empty(t, seen.req.Header.Get("Proxy-Authorization"))
}

func TestEntranceRefusals(t *testing.T) {
	f := newEntranceFixture(t)
	grant, err := f.sb.Grant(withGateways(core.JobGrant{Job: "job/1"}, "priv"))
	require.NoError(t, err)
	status, _, _ := f.connect(grant, "", "private.example:443")
	require.Equal(t, http.StatusProxyAuthRequired, status)
	status, _, _ = f.connect(grant, "orc:wrong", "private.example:443")
	require.Equal(t, http.StatusProxyAuthRequired, status)
	status, _, _ = f.connect(grant, "orc:"+grant.Token, "private.example:443")
	require.Equal(t, http.StatusOK, status)

	// a process left by a finished job is refused, also while a later job runs
	f.sb.Revoke(grant.Token)
	status, _, _ = f.connect(grant, "orc:"+grant.Token, "private.example:443")
	require.Equal(t, http.StatusProxyAuthRequired, status)
	later, err := f.sb.Grant(withGateways(core.JobGrant{Job: "job/2", Push: []core.PushRef{{Repo: "a/b", Branch: "x"}}}, "priv"))
	require.NoError(t, err)
	status, _, _ = f.connect(later, "orc:"+grant.Token, "private.example:443")
	require.Equal(t, http.StatusProxyAuthRequired, status)
	status, _, _ = f.connect(later, "orc:"+later.Token, "private.example:443")
	require.Equal(t, http.StatusOK, status)
	require.Empty(t, f.tun.seen)
}

func TestEntranceRawTunnel(t *testing.T) {
	f := newEntranceFixture(t)
	grant, err := f.sb.Grant(withGateways(core.JobGrant{Job: "job/1"}, "priv"))
	require.NoError(t, err)
	up := x509.NewCertPool()
	up.AddCert(f.upstream.Certificate())
	// an unclaimed host and a claimed but ungranted one are not decrypted:
	// the client sees the upstream's own certificate
	for _, host := range []string{"example.com", "github.example"} {
		c := f.client(grant.HTTPSProxy, up)
		c.Transport.(*http.Transport).TLSClientConfig.ServerName = "example.com"
		resp, err := c.Get("https://" + host + "/")
		require.NoError(t, err, host)
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		require.Equal(t, "upstream", string(body))
		require.Equal(t, "203.0.113.5:443", <-f.dials)
	}
	require.Empty(t, f.tun.seen)

	// blocked addresses are refused on the CONNECT
	for _, target := range []string{"127.0.0.1:443", "10.1.2.3:443", "[::1]:443", "0.0.0.0:443"} {
		status, _, _ := f.connect(grant, "orc:"+grant.Token, target)
		require.Equal(t, http.StatusForbidden, status, target)
	}
	// a port other than 443 is never decrypted
	status, _, _ := f.connect(grant, "orc:"+grant.Token, "private.example:8443")
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, "203.0.113.5:8443", <-f.dials)
}

func TestEntranceHostMismatch(t *testing.T) {
	f := newEntranceFixture(t)
	grant, err := f.sb.Grant(withGateways(core.JobGrant{Job: "job/1"}, "priv"))
	require.NoError(t, err)
	status, conn, br := f.connect(grant, "orc:"+grant.Token, "private.example:443")
	require.Equal(t, http.StatusOK, status)
	tc := tls.Client(&bufferedConn{Conn: conn, r: br}, &tls.Config{RootCAs: f.pool(), ServerName: "private.example", NextProtos: []string{"http/1.1"}, MinVersion: tls.VersionTLS12})
	require.NoError(t, tc.Handshake())
	require.Equal(t, "http/1.1", tc.ConnectionState().NegotiatedProtocol)
	_, err = io.WriteString(tc, "GET / HTTP/1.1\r\nHost: github.example\r\n\r\n")
	require.NoError(t, err)
	resp, err := http.ReadResponse(bufio.NewReader(tc), nil)
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusMisdirectedRequest, resp.StatusCode)
	require.Empty(t, f.tun.seen)
}

type bufferedConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *bufferedConn) Read(p []byte) (int, error) { return c.r.Read(p) }

func TestEntranceRefusalOfProxyReachesTool(t *testing.T) {
	f := newEntranceFixture(t)
	f.tun.handle = func(*http.Request) *http.Response {
		rec := httptest.NewRecorder()
		http.Error(rec, "proxy priv: the grant refuses it", http.StatusForbidden)
		return rec.Result()
	}
	grant, err := f.sb.Grant(withGateways(core.JobGrant{Job: "job/1"}, "priv"))
	require.NoError(t, err)
	resp, err := f.client(grant.HTTPSProxy, f.pool()).Get("https://private.example/")
	require.NoError(t, err)
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusForbidden, resp.StatusCode)
	require.Contains(t, string(body), "proxy priv: the grant refuses it")
}

func TestEntranceDaemonToken(t *testing.T) {
	f := newEntranceFixture(t)
	daemon := "daemon:" + f.drv.spec.DaemonToken
	// no job runs: raw tunnel, no credential
	g0 := core.SandboxGrant{HTTPSProxy: "http://" + f.entranceAddr(t)}
	status, _, _ := f.connect(g0, daemon, "private.example:443")
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, "203.0.113.5:443", <-f.dials)
	status, _, _ = f.connect(g0, "daemon:wrong", "private.example:443")
	require.Equal(t, http.StatusProxyAuthRequired, status)

	// a job that is granted both: the daemon acts for the Daemon proxy only,
	// with no job, push, repositories or settings
	grant, err := f.sb.Grant(core.JobGrant{Job: "job/1", Push: []core.PushRef{{Repo: "a/b", Branch: "x"}}, Repos: []string{"a/b"},
		Access: map[string]map[string]any{"priv": {"s": 1}, "gh": {}}})
	require.NoError(t, err)
	c := f.client("http://"+daemon+"@"+f.entranceAddr(t), f.pool())
	resp, err := c.Get("https://private.example/x")
	require.NoError(t, err)
	_ = resp.Body.Close()
	seen := <-f.tun.seen
	require.Equal(t, "priv", seen.proxy)
	require.Equal(t, core.JobGrant{Access: map[string]map[string]any{"priv": {}}}, seen.access)

	// github.example is claimed by a proxy without Daemon: undecrypted
	status, _, _ = f.connect(grant, daemon, "github.example:443")
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, "203.0.113.5:443", <-f.dials)
	require.Empty(t, f.tun.seen)
}

func (f *entranceFixture) entranceAddr(t *testing.T) string {
	t.Helper()
	g, err := f.sb.Grant(core.JobGrant{Access: map[string]map[string]any{"gh": {}}})
	require.NoError(t, err)
	f.sb.Revoke(g.Token)
	u, err := url.Parse(g.HTTPSProxy)
	require.NoError(t, err)
	return u.Host
}

func TestEntranceStreams(t *testing.T) {
	f := newEntranceFixture(t)
	release := make(chan struct{})
	f.tun.handle = func(req *http.Request) *http.Response {
		pr, pw := io.Pipe()
		go func() {
			_, _ = io.WriteString(pw, "data: 1\n\n")
			<-release
			_, _ = io.WriteString(pw, "data: 2\n\n")
			_ = pw.Close()
		}()
		_ = req
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: pr}
	}
	grant, err := f.sb.Grant(withGateways(core.JobGrant{Job: "job/1"}, "priv"))
	require.NoError(t, err)
	resp, err := f.client(grant.HTTPSProxy, f.pool()).Get("https://private.example/stream")
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	br := bufio.NewReader(resp.Body)
	line, err := br.ReadString('\n')
	require.NoError(t, err)
	require.Equal(t, "data: 1\n", line, "the first chunk arrives before the answer ends")
	close(release)
	rest, err := io.ReadAll(br)
	require.NoError(t, err)
	require.Equal(t, "\ndata: 2\n\n", string(rest))
}

// slowBody yields first bytes, waits for gate, then yields the rest.
type slowBody struct {
	first, rest int
	gate        <-chan struct{}
	waited      bool
}

func (b *slowBody) Read(p []byte) (int, error) {
	if b.first == 0 && !b.waited {
		select {
		case <-b.gate:
		case <-time.After(10 * time.Second):
		}
		b.waited = true
	}
	left := &b.first
	if b.waited {
		left = &b.rest
	}
	if *left == 0 {
		return 0, io.EOF
	}
	n := min(len(p), *left)
	clear(p[:n])
	*left -= n
	return n, nil
}

func TestEntranceStreamsLargeRequestBody(t *testing.T) {
	f := newEntranceFixture(t)
	gate := make(chan struct{})
	var total int64
	f.tun.handle = func(req *http.Request) *http.Response {
		buf := make([]byte, 64<<10)
		opened := false
		for {
			n, err := req.Body.Read(buf)
			total += int64(n)
			if !opened && total >= 1<<20 {
				opened = true
				close(gate) // the body is read before the client has sent it all
			}
			if err != nil {
				break
			}
		}
		rec := httptest.NewRecorder()
		_, _ = rec.WriteString("done")
		return rec.Result()
	}
	grant, err := f.sb.Grant(withGateways(core.JobGrant{Job: "job/1"}, "priv"))
	require.NoError(t, err)
	body := &slowBody{first: 1 << 20, rest: 99 << 20, gate: gate}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "https://private.example/push", body)
	require.NoError(t, err)
	resp, err := f.client(grant.HTTPSProxy, f.pool()).Do(req)
	require.NoError(t, err)
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	require.Equal(t, "done", string(b))
	require.Equal(t, int64(100<<20), total)
	<-f.tun.seen
}

func TestEntranceCAInstallAndWake(t *testing.T) {
	f := newEntranceFixture(t)
	require.Equal(t, 1, f.drv.execs, "the CA is installed at Create")
	require.Contains(t, string(f.drv.pem()), "BEGIN CERTIFICATE")

	// the CA is private: a grant without a proxy with hosts has no variables
	grant, err := f.sb.Grant(withGateways(core.JobGrant{}, "plain"))
	require.NoError(t, err)
	require.Empty(t, grant.Env)
	require.Empty(t, grant.HTTPSProxy)
	require.Empty(t, grant.CABundle)

	// the host driver has no entrance and no CA: no variables, no install
	drv := &loopSandbox{}
	hb, err := worker.GatewayDriver{Driver: drv, Proxies: []worker.Proxy{{Name: "priv", Hosts: []string{"private.example"}, Env: func() (map[string]string, error) {
		return map[string]string{"KEY": "dummy"}, nil
	}}}}.Create(context.Background(), core.SandboxSpec{ID: "h"})
	require.NoError(t, err)
	g, err := hb.Grant(withGateways(core.JobGrant{}, "priv"))
	require.NoError(t, err)
	require.Empty(t, g.Env)
	require.Empty(t, g.HTTPSProxy)
	require.Empty(t, drv.env)
	require.NotContains(t, drv.spec.Gateways, core.Entrance)
}

func TestEntranceInstallFailure(t *testing.T) {
	drv := &entranceSandbox{exitErr: 3}
	_, err := worker.GatewayDriver{Driver: drv, Entrance: true, Proxies: []worker.Proxy{{Name: "priv", Hosts: []string{"a.example"}}}}.Create(context.Background(), core.SandboxSpec{ID: "x"})
	require.ErrorContains(t, err, "install the sandbox CA")
	require.True(t, strings.Contains(err.Error(), "exit code 3"))
}

func (t *fakeTunnel) ToolRoundTrip(context.Context, string, *http.Request) (*http.Response, error) {
	return nil, io.EOF
}

// sleepingEntranceSandbox can sleep; Attach returns it asleep.
type sleepingEntranceSandbox struct{ entranceSandbox }

func (d *sleepingEntranceSandbox) Sleep(context.Context) error { return nil }
func (d *sleepingEntranceSandbox) Wake(context.Context) error  { return nil }
func (d *sleepingEntranceSandbox) Attach(_ context.Context, spec core.SandboxSpec) (core.Sandbox, error) {
	d.spec = spec
	return d, nil
}

func TestEntranceInstallsCAAtCreateAndWakeOnly(t *testing.T) {
	ctx := context.Background()
	drv := &sleepingEntranceSandbox{}
	sbs := worker.GatewayDriver{Driver: drv, Entrance: true, Proxies: []worker.Proxy{{Name: "priv", Hosts: []string{"a.example"}}}}
	sb, err := sbs.Create(ctx, core.SandboxSpec{ID: "sb"})
	require.NoError(t, err)
	require.Equal(t, 1, drv.execs)
	first := drv.pem()
	require.NoError(t, sb.(core.Sleeper).Sleep(ctx))
	require.NoError(t, sb.(core.Sleeper).Wake(ctx))
	require.Equal(t, 2, drv.execs)
	require.NotEqual(t, first, drv.pem(), "a woken sandbox gets a new CA")
	require.NoError(t, sb.Destroy(ctx))

	// an attached sandbox is asleep and runs no commands
	drv = &sleepingEntranceSandbox{}
	sb, err = worker.GatewayDriver{Driver: drv, Entrance: true, Proxies: sbs.Proxies}.Attach(ctx, core.SandboxSpec{ID: "sb"})
	require.NoError(t, err)
	require.Zero(t, drv.execs)
	require.NoError(t, sb.(core.Sleeper).Wake(ctx))
	require.Equal(t, 1, drv.execs)
	require.NoError(t, sb.Destroy(ctx))
}

func (d *sleepingEntranceSandbox) Create(_ context.Context, spec core.SandboxSpec) (core.Sandbox, error) {
	d.spec = spec
	return d, nil
}

// a request on a connection that was open before Revoke is not served.
func TestEntranceRevokeClosesOpenConnection(t *testing.T) {
	f := newEntranceFixture(t)
	grant, err := f.sb.Grant(withGateways(core.JobGrant{Job: "job/1"}, "priv"))
	require.NoError(t, err)
	c := f.client(grant.HTTPSProxy, f.pool())
	get := func() int {
		resp, err := c.Get("https://private.example/x")
		if err != nil {
			// the client reports a 407 on a reused tunnel as an error
			require.ErrorContains(t, err, "Proxy Authentication Required")
			return http.StatusProxyAuthRequired
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	require.Equal(t, http.StatusOK, get())
	require.Equal(t, http.StatusOK, get())
	f.sb.Revoke(grant.Token)
	require.Equal(t, http.StatusProxyAuthRequired, get())
}

// the daemon token stops working on an open connection when no running job
// is granted the host any more.
func TestEntranceDaemonTokenEndsWithJob(t *testing.T) {
	f := newEntranceFixture(t)
	grant, err := f.sb.Grant(core.JobGrant{Job: "job/1", Access: map[string]map[string]any{"priv": {}}})
	require.NoError(t, err)
	c := f.client("http://daemon:"+f.drv.spec.DaemonToken+"@"+f.entranceAddr(t), f.pool())
	get := func() int {
		resp, err := c.Get("https://private.example/x")
		if err != nil {
			// the client reports a 407 on a reused tunnel as an error
			require.ErrorContains(t, err, "Proxy Authentication Required")
			return http.StatusProxyAuthRequired
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	require.Equal(t, http.StatusOK, get())
	f.sb.Revoke(grant.Token)
	<-f.tun.seen
	// the old connection refuses; a new one is a raw tunnel to the real
	// host (its certificate is not the sandbox CA's), never the proxy
	resp, err := c.Get("https://private.example/x")
	if err == nil {
		_ = resp.Body.Close()
		require.Equal(t, http.StatusProxyAuthRequired, resp.StatusCode)
	}
	require.Empty(t, f.tun.seen)
}
