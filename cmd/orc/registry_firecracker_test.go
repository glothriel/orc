//go:build integration && firecracker

package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base32"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/cp"
	"orc/internal/integrations/oci"
	"orc/internal/plugin"
	"orc/internal/sandbox/firecracker"
	"orc/internal/script"
	"orc/internal/secret"
	"orc/internal/sys"
	grpctransport "orc/internal/transport/grpc"
	"orc/internal/worker"
)

const (
	regUser    = "reg-user"
	regPass    = "reg-pass-s3cret"
	regService = "test-registry"
	// regHost is the registry's name inside the sandbox: only hosts.toml
	// knows where it is.
	regHost = "registry.test:5000"
)

// tokenIssuer is a registry token endpoint: Basic credentials in, a signed
// bearer token for the requested pull/push scopes out.
type tokenIssuer struct {
	key     *ecdsa.PrivateKey
	certPEM []byte
	kid     string
}

func newTokenIssuer(t *testing.T) *tokenIssuer {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "orc-test-issuer"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	require.NoError(t, err)
	pub, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	require.NoError(t, err)
	// the libtrust key id the registry looks the key up by: the first 240
	// bits of the SHA-256 of the DER public key, base32, in groups of four
	sum := sha256.Sum256(pub)
	enc := base32.StdEncoding.EncodeToString(sum[:30])
	var groups []string
	for i := 0; i < len(enc); i += 4 {
		groups = append(groups, enc[i:i+4])
	}
	return &tokenIssuer{key: key, kid: strings.Join(groups, ":"),
		certPEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})}
}

func (ti *tokenIssuer) jwt(t *testing.T, scope string) string {
	b64 := base64.RawURLEncoding.EncodeToString
	header, _ := json.Marshal(map[string]string{"typ": "JWT", "alg": "ES256", "kid": ti.kid})
	type access struct {
		Type    string   `json:"type"`
		Name    string   `json:"name"`
		Actions []string `json:"actions"`
	}
	accesses := []access{}
	if parts := strings.Split(scope, ":"); len(parts) == 3 && parts[0] == "repository" {
		accesses = append(accesses, access{Type: "repository", Name: parts[1], Actions: strings.Split(parts[2], ",")})
	}
	now := time.Now()
	claims, _ := json.Marshal(map[string]any{
		"iss": "orc-test-issuer", "sub": regUser, "aud": regService,
		"exp": now.Add(5 * time.Minute).Unix(), "nbf": now.Add(-time.Minute).Unix(), "iat": now.Unix(),
		"jti": fmt.Sprint(now.UnixNano()), "access": accesses,
	})
	signing := b64(header) + "." + b64(claims)
	h := sha256.Sum256([]byte(signing))
	r, s, err := ecdsa.Sign(rand.Reader, ti.key, h[:])
	require.NoError(t, err)
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return signing + "." + b64(sig)
}

// serve starts the endpoint on 127.0.0.1 and returns its url.
func (ti *tokenIssuer) serve(t *testing.T) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, ok := r.BasicAuth()
		if !ok || u != regUser || p != regPass || r.URL.Query().Get("service") != regService {
			http.Error(w, "bad credentials", http.StatusUnauthorized)
			return
		}
		tok := ti.jwt(t, r.URL.Query().Get("scope"))
		_ = json.NewEncoder(w).Encode(map[string]any{"token": tok, "expires_in": 300})
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// startRegistry runs registry:2 with token auth on a free host port and
// returns the port.
func startRegistry(t *testing.T, ti *tokenIssuer, realm string) int {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "issuer.crt"), ti.certPEM, 0o644))
	port := freePort(t)
	name := fmt.Sprintf("orc-registry-test-%d", port)
	out, err := exec.Command("docker", "run", "-d", "--rm", "--name", name,
		"-p", fmt.Sprintf("127.0.0.1:%d:5000", port),
		"-v", dir+":/certs:ro",
		"-e", "REGISTRY_AUTH=token",
		"-e", "REGISTRY_AUTH_TOKEN_REALM="+realm,
		"-e", "REGISTRY_AUTH_TOKEN_SERVICE="+regService,
		"-e", "REGISTRY_AUTH_TOKEN_ISSUER=orc-test-issuer",
		"-e", "REGISTRY_AUTH_TOKEN_ROOTCERTBUNDLE=/certs/issuer.crt",
		"registry:2").CombinedOutput()
	require.NoError(t, err, string(out))
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", name).Run() })
	require.Eventually(t, func() bool {
		resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/v2/", port))
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusUnauthorized
	}, 30*time.Second, 200*time.Millisecond)
	return port
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = l.Close() }()
	return l.Addr().(*net.TCPAddr).Port
}

// pushImage builds a tiny image on the host and pushes it to the registry
// as regHost-less localhost name, logging in with the credentials.
func pushImage(t *testing.T, port int) {
	t.Helper()
	cfg, ctxDir := t.TempDir(), t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(ctxDir, "hello.txt"), []byte("hello from the private registry\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(ctxDir, "Dockerfile"), []byte("FROM scratch\nCOPY hello.txt /hello.txt\n"), 0o644))
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	run := func(stdin string, args ...string) {
		cmd := exec.Command("docker", args...)
		cmd.Env = append(os.Environ(), "DOCKER_CONFIG="+cfg)
		cmd.Stdin = strings.NewReader(stdin)
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
	}
	run("", "build", "-q", "-t", addr+"/app:1", ctxDir)
	run(regPass, "login", "-u", regUser, "--password-stdin", addr)
	run("", "push", "-q", addr+"/app:1")
}

// TestFirecrackerPrivateRegistry: a sandbox pulls an image from, and builds
// FROM, a token-auth registry through a proxy whose prepare script gets the
// bearer token with oci.token; the sandbox holds no registry credential.
// Needs /dev/kvm, docker and the artifacts of a dev build, signalled by
// ORC_FC_ROOTFS and ORC_FC_BOOT.
func TestFirecrackerPrivateRegistry(t *testing.T) {
	rootfs, boot := os.Getenv("ORC_FC_ROOTFS"), os.Getenv("ORC_FC_BOOT")
	if rootfs == "" || boot == "" {
		t.Skip("ORC_FC_ROOTFS and ORC_FC_BOOT (artifact directories) are not set")
	}
	if _, err := os.Stat("/dev/kvm"); err != nil {
		t.Skip("no /dev/kvm")
	}
	if err := exec.Command("docker", "info").Run(); err != nil {
		t.Skip("docker is not available")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	t.Setenv("ORC_TEST_REG_USER", regUser)
	t.Setenv("ORC_TEST_REG_PASS", regPass)

	ti := newTokenIssuer(t)
	realm := ti.serve(t) + "/token"
	regPort := startRegistry(t, ti, realm)
	pushImage(t, regPort)
	base, err := url.Parse(fmt.Sprintf("http://127.0.0.1:%d", regPort))
	require.NoError(t, err)

	resolver := secret.NewResolver(sys.NewClock())
	contrib, err := oci.Plugin().Build(plugin.PluginDeps{Clock: sys.NewClock(), Secrets: resolver}, emptyDecoder{})
	require.NoError(t, err)
	prepare := func(body string) *script.Script {
		sc, err := script.Compile("registry", cp.ScriptParams, body)
		require.NoError(t, err)
		return sc
	}
	authed := prepare(fmt.Sprintf(`const token = oci.token({realm: %q, service: %q, path: req.path,
  username: secret("env:ORC_TEST_REG_USER"), password: secret("env:ORC_TEST_REG_PASS")});
req.headers["Authorization"] = "Bearer " + token;`, realm, regService))
	plain := prepare(`const p = req.path;`)

	// the same fixed port, the same registry; two CPs, with and without the
	// credential
	startCP := func(sc *script.Script) *grpctransport.EgressClient {
		srv := grpctransport.NewServer("127.0.0.1:0", []string{"e1"}, func(context.Context, string) (string, error) { return "worker-token", nil }, sys.NewClock(), nil)
		srv.HandleEgress(cp.NewEgress(map[string]cp.Proxy{
			"registry": &cp.ScriptProxy{Name: "registry", Base: base, Script: sc, Funcs: contrib.ScriptFunctions, Secrets: resolver},
		}, nil, nil))
		addr, err := srv.Listen(ctx)
		require.NoError(t, err)
		go func() { _ = srv.Serve(ctx, noWorkers{}) }()
		c := grpctransport.NewEgressClient(addr, "worker-token")
		t.Cleanup(func() { _ = c.Close() })
		return c
	}
	withCred, withoutCred := startCP(authed), startCP(plain)

	port := freePort(t)
	envSc, err := script.Compile("registry", worker.EnvParams, "return { REG_URL: url }")
	require.NoError(t, err)
	proxies := []worker.Proxy{{Name: "registry", Env: worker.ScriptEnv(envSc), Port: port, NoToken: true}}
	driver := firecracker.New(firecracker.Config{RootfsDir: rootfs, BootDir: boot, Runner: "orc-sandbox-runner", Root: t.TempDir()})
	runIn := func(tunnel *grpctransport.EgressClient, body string) (int, string) {
		var out bytes.Buffer
		code, err := runInSandbox(ctx, worker.GatewayDriver{Driver: driver, Tunnel: tunnel, Proxies: proxies}, withGateways(core.JobGrant{Job: "i/n/1"}, "registry"), core.SandboxExec{Args: []string{"bash", "-c", body}, Stdout: &out, Stderr: &out}, slog.New(slog.DiscardHandler))
		require.NoError(t, err, out.String())
		return code, out.String()
	}

	// a static hosts.toml, as documented in docs/reference/plugins/oci.md: no
	// header and no token, the proxy has `token: none`. server is the
	// registry's own address, unreachable from the sandbox, so only the mirror
	// entry can succeed; the mirror is plain http, so no skip_verify.
	setup := fmt.Sprintf(`set -e
d=/etc/docker/certs.d/%[1]s
sudo mkdir -p "$d"
sudo tee "$d/hosts.toml" >/dev/null <<TOML
server = "https://%[1]s"
[host."http://127.0.0.1:%[2]d"]
  tools = ["pull", "resolve", "referrers"]
TOML
test "$REG_URL" = "http://127.0.0.1:%[2]d"
`, regHost, port)

	code, out := runIn(withCred, setup+fmt.Sprintf(`
docker pull -q %[1]s/app:1
mkdir b && cd b
printf 'FROM %[1]s/app:1\n' > Dockerfile
docker build -q -t built:1 .
docker image inspect built:1 >/dev/null
echo pulled-and-built
# no registry credential anywhere in the sandbox
if env | grep -F -e %[2]q -e %[3]q; then echo credential-in-env; exit 1; fi
if [ -d ~/.docker ] && grep -rF -e %[2]q -e %[3]q ~/.docker; then echo credential-in-docker-config; exit 1; fi
if sudo grep -rF -e %[3]q /etc/docker 2>/dev/null; then echo credential-in-etc; exit 1; fi
`, regHost, regUser, regPass))
	require.Equal(t, 0, code, out)
	require.Contains(t, out, "pulled-and-built")

	// without the credential in the proxy the same pull fails on auth
	code, out = runIn(withoutCred, setup+fmt.Sprintf("docker pull -q %s/app:1", regHost))
	require.NotEqual(t, 0, code, out)
	require.Regexp(t, `(?i)unauthorized|401|authentication|token`, out)
}

type emptyDecoder struct{}

func (emptyDecoder) Decode(any) error { return nil }
