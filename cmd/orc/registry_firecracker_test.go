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
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/goccy/go-yaml"
	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/cp"
	"orc/internal/integrations/oci"
	"orc/internal/plugin"
	"orc/internal/sandbox/firecracker"
	"orc/internal/secret"
	"orc/internal/sys"
	"orc/internal/worker"
)

const (
	regUser    = "reg-user"
	regPass    = "reg-pass-s3cret"
	regService = "test-registry"
	// regHost is the registry's name inside the sandbox: a host nothing
	// resolves, which only the worker's oci/fakereg claims and the entrance
	// answers for.
	regHost = "registry.fake.test"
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
func pushImage(t *testing.T, port int, tag string) {
	t.Helper()
	cfg, ctxDir := t.TempDir(), t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(ctxDir, "hello.txt"), []byte("hello from the private registry "+tag+"\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(ctxDir, "Dockerfile"), []byte("FROM scratch\nCOPY hello.txt /hello.txt\n"), 0o644))
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	run := func(stdin string, args ...string) {
		cmd := exec.Command("docker", args...)
		cmd.Env = append(os.Environ(), "DOCKER_CONFIG="+cfg)
		cmd.Stdin = strings.NewReader(stdin)
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
	}
	run("", "build", "-q", "-t", addr+"/app:"+tag, ctxDir)
	run(regPass, "login", "-u", regUser, "--password-stdin", addr)
	run("", "push", "-q", addr+"/app:"+tag)
}

// registryTunnel is the CP's egress in process: it carries the worker's
// requests to the CP's proxies. It has no tool calls.
type registryTunnel struct{ egress *cp.Egress }

func (r registryTunnel) RoundTrip(ctx context.Context, proxy string, access core.JobGrant, req *http.Request) (*http.Response, error) {
	return r.egress.Egress(ctx, "laptop", proxy, access, req)
}

func (registryTunnel) ToolRoundTrip(context.Context, string, *http.Request) (*http.Response, error) {
	return nil, core.ErrNoToolCall
}

// yamlText is a plugin's config, decoded from YAML text.
type yamlText string

func (d yamlText) Decode(v any) error { return yaml.Unmarshal([]byte(d), v) }

// TestFirecrackerPrivateRegistry: a sandbox pulls an image from, and builds
// FROM, a token-auth registry that the plugin oci grants as oci/fakereg. The
// daemon pulls with its own daemon token through the entrance, which names
// the registry's host; the control plane gets the bearer token, and the
// sandbox holds no registry credential. The same pull fails without the
// grant, and works again after the sandbox slept and woke (dockerd then runs
// with the daemon token it stored).
//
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
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	t.Setenv("ORC_TEST_REG_USER", regUser)
	t.Setenv("ORC_TEST_REG_PASS", regPass)

	ti := newTokenIssuer(t)
	realm := ti.serve(t) + "/token"
	regPort := startRegistry(t, ti, realm)
	pushImage(t, regPort, "1")
	pushImage(t, regPort, "2")

	// the control plane's side: the registry is behind the proxy, which
	// holds the credentials
	resolver := secret.NewResolver(sys.NewClock())
	contrib, err := oci.Plugin().Build(plugin.PluginDeps{Clock: sys.NewClock(), Secrets: resolver},
		yamlText(fmt.Sprintf("registries:\n  fakereg:\n    url: http://127.0.0.1:%d\n    username: env:ORC_TEST_REG_USER\n    password: env:ORC_TEST_REG_PASS\n", regPort)))
	require.NoError(t, err)
	tunnel := registryTunnel{cp.NewEgress(contrib.Proxies, nil, nil)}

	// the worker's side: the plugin claims the registry's host
	workerCfg := yamlText("registries:\n  fakereg:\n    url: https://" + regHost + "\n")
	sps, err := oci.Plugin().(plugin.SandboxPlugin).SandboxProxies(workerCfg)
	require.NoError(t, err)
	var proxies []worker.Proxy
	for _, p := range sps {
		proxies = append(proxies, worker.Proxy{Name: p.Name, Hosts: p.Hosts, Daemon: p.Daemon})
	}
	require.Equal(t, "oci/fakereg", proxies[0].Name)

	driver := firecracker.New(firecracker.Config{RootfsDir: rootfs, BootDir: boot, Runner: "orc-sandbox-runner", Root: t.TempDir()})
	gw := worker.GatewayDriver{Driver: driver, Tunnel: tunnel, Proxies: proxies, Entrance: true, Logger: slog.New(slog.DiscardHandler)}
	sb, err := gw.Create(ctx, core.SandboxSpec{ID: "registry-test"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = sb.Destroy(context.WithoutCancel(ctx)) })

	// run grants the proxies and runs the plugin's plugin setup, as the
	// worker does at every grant, then the script.
	run := func(grantProxies []string, body string) (int, string) {
		t.Helper()
		grant, err := sb.Grant(grantAccess(grantProxies, nil))
		require.NoError(t, err)
		defer sb.Revoke(grant.Token)
		var out bytes.Buffer
		exec := func(script string) int {
			code, err := sb.Exec(ctx, core.SandboxExec{Args: []string{"bash", "-c", script}, Env: grant.Env, Stdout: &out, Stderr: &out})
			require.NoError(t, err, out.String())
			return code
		}
		granted := map[string]map[string]any{}
		for _, g := range grantProxies {
			granted[g] = map[string]any{}
		}
		setup, err := oci.Plugin().(plugin.PluginSetupPlugin).PluginSetup(workerCfg, granted)
		require.NoError(t, err)
		for _, c := range setup.Commands {
			require.Zero(t, exec("set -e\n"+c), out.String())
		}
		code := exec(body)
		t.Logf("exit %d:\n%s", code, out.String())
		return code, out.String()
	}
	noCredential := fmt.Sprintf(`
if env | grep -F -e %[1]q -e %[2]q; then echo credential-in-env; exit 1; fi
if [ -d ~/.docker ] && grep -rF -e %[1]q -e %[2]q ~/.docker; then echo credential-in-docker-config; exit 1; fi
if sudo grep -rF -e %[2]q /etc/docker 2>/dev/null; then echo credential-in-etc; exit 1; fi
`, regUser, regPass)
	granted := []string{"oci/fakereg"}

	// without the grant the same pull fails: the host is no proxy's for the
	// job, so the daemon gets a raw tunnel to a name nothing resolves
	code, out := run(nil, "docker pull -q "+regHost+"/app:1")
	require.NotEqual(t, 0, code, out)

	// granted: pull and build FROM the private image, no credential held
	code, out = run(granted, fmt.Sprintf(`set -e
docker pull -q %[1]s/app:1
mkdir -p b && cd b
printf 'FROM %[1]s/app:1\n' > Dockerfile
docker build -q -t built:1 .
docker image inspect built:1 >/dev/null
echo pulled-and-built
`, regHost)+noCredential)
	require.Equal(t, 0, code, out)
	require.Contains(t, out, "pulled-and-built")

	// after a stop and wake the daemon starts again with its stored token
	sl, ok := sb.(core.Sleeper)
	require.True(t, ok, "the firecracker sandbox sleeps")
	require.NoError(t, sl.Sleep(ctx))
	require.NoError(t, sl.Wake(ctx))
	code, out = run(granted, fmt.Sprintf(`set -e
docker pull -q %[1]s/app:2
echo pulled-after-wake
`, regHost)+noCredential)
	require.Equal(t, 0, code, out)
	require.Contains(t, out, "pulled-after-wake")

	// and still no grant, no pull
	code, out = run(nil, "docker rmi -f "+regHost+"/app:2 >/dev/null; docker pull -q "+regHost+"/app:2")
	require.NotEqual(t, 0, code, out)
}
