//go:build integration

package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha512"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/integrations/github"
)

const (
	privateHost  = "private.fake.test"
	privateToken = "fake-private-token"
)

// fakePrivateHost is the upstream of the hand-written proxy `fakeprivate`:
// git smart HTTP for the repositories under root, a plain path and an npm
// tarball, all only with the credential the proxy's prepare adds. The sandbox
// reaches it only as privateHost, through the entrance.
func fakePrivateHost(t *testing.T, root string, tarball []byte) *url.URL {
	t.Helper()
	git := gitBackend(t, root)
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+privateToken))
	mux := http.NewServeMux()
	mux.HandleFunc("/plain", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("private-ok")) })
	mux.HandleFunc("/npm/leftpad-1.0.0.tgz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(tarball) })
	mux.Handle("/", git)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != want {
			w.Header().Set("WWW-Authenticate", `Basic realm="fake"`)
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	require.NoError(t, err)
	return u
}

// fakePublicHost is a TLS host no proxy claims, on a non-loopback address of
// this machine (the worker refuses loopback): its certificate is signed by
// nothing the sandbox trusts, so a client that verifies it with the host's own
// certificate shows the entrance did not decrypt the connection. It returns
// the base URL and the certificate (PEM).
func fakePublicHost(t *testing.T) (string, []byte) {
	t.Helper()
	var ip net.IP
	addrs, err := net.InterfaceAddrs()
	require.NoError(t, err)
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && !n.IP.IsLoopback() {
			ip = n.IP
			break
		}
	}
	if ip == nil {
		t.Skip("no non-loopback IPv4 address for the public fake host")
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "public.fake"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, IsCA: true, BasicConstraintsValid: true,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, IPAddresses: []net.IP{ip},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	require.NoError(t, err)
	lis, err := net.Listen("tcp", net.JoinHostPort(ip.String(), "0"))
	require.NoError(t, err)
	srv := &httptest.Server{Listener: lis, Config: &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("public-ok"))
	}), ReadHeaderTimeout: time.Second}}
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}, MinVersion: tls.VersionTLS12}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return "https://" + lis.Addr().String(), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// npmFixture is a package tarball and a project whose lockfile names it at the
// private host.
func npmFixture(t *testing.T) ([]byte, map[string]string) {
	t.Helper()
	pkg := `{"name":"leftpad","version":"1.0.0"}`
	var raw bytes.Buffer
	gz := gzip.NewWriter(&raw)
	tw := tar.NewWriter(gz)
	require.NoError(t, tw.WriteHeader(&tar.Header{Name: "package/package.json", Mode: 0o644, Size: int64(len(pkg))}))
	_, err := tw.Write([]byte(pkg))
	require.NoError(t, err)
	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())
	sum := sha512.Sum512(raw.Bytes())
	lock := fmt.Sprintf(`{"name":"p","version":"1.0.0","lockfileVersion":3,"requires":true,"packages":{
"":{"name":"p","version":"1.0.0","dependencies":{"leftpad":"1.0.0"}},
"node_modules/leftpad":{"version":"1.0.0","resolved":"https://%s/npm/leftpad-1.0.0.tgz","integrity":"sha512-%s"}}}`,
		privateHost, base64.StdEncoding.EncodeToString(sum[:]))
	return raw.Bytes(), map[string]string{
		"npmproj/package.json":      `{"name":"p","version":"1.0.0","dependencies":{"leftpad":"1.0.0"}}`,
		"npmproj/package-lock.json": lock,
	}
}

const vmToolsWorkflow = `version: 1
name: tools
workspace: { repo: org/api, branch: "bot/{{input.issue}}", from: main }
defaults: { on: { failed: bad } }
sandbox:
  access:
    fakeprivate: {}
nodes:
  accept:
    type: shell
    cmd: "PRIVATE=%s PUBLIC_URL={{input.public_url}} PUBLIC_CA={{input.public_ca}} bash accept/accept.sh"
    timeout: 30m
    on: { pass: done, fail: bad }
  done: { type: end }
  bad: { type: end, status: failed }
`

// TestFirecrackerToolsAndContainers is the acceptance of the entrance (R10,
// R15): in a firecracker sandbox, docker build (host network, HTTPS_PROXY as a
// build argument, the CA bundle as a build secret) fetches a private git
// dependency with uv and with cargo; docker run with the same variables
// reaches a granted host; unmodified git clone, git push of a pack over 50 MB,
// curl and npm ci reach a granted fake private host through the sandbox CA;
// and a host nothing claims works undecrypted. Only fake hosts are used.
//
// Needs /dev/kvm, docker, the local artifacts of a dev build and the network
// for base images (python, rust, curl), so it is skipped without
// ORC_FC_ROOTFS and ORC_FC_BOOT, as in CI: it is not part of any automatic run.
func TestFirecrackerToolsAndContainers(t *testing.T) {
	if os.Getenv("ORC_FC_ROOTFS") == "" || os.Getenv("ORC_FC_BOOT") == "" {
		t.Skip("ORC_FC_ROOTFS and ORC_FC_BOOT (artifact directories) are not set")
	}
	tarball, npmFiles := npmFixture(t)
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join("testdata", "sandbox", name))
		require.NoError(t, err)
		return string(b)
	}
	f := newDevFixture(t, nil, "")
	files := map[string]string{
		".orc/repo.yaml":          "description: API\nbase: main\n",
		"README.md":               "api\n",
		"accept/accept.sh":        read("accept.sh"),
		"accept/uv.Dockerfile":    read("uv.Dockerfile"),
		"accept/cargo.Dockerfile": read("cargo.Dockerfile"),
	}
	for p, c := range npmFiles {
		files[p] = c
	}
	require.NoError(t, os.RemoveAll(f.bare))
	f.bare = makeRemote(t, f.remotes, "org/api", files)
	makeRemote(t, f.remotes, "acme/uvdep", map[string]string{
		"pyproject.toml": "[project]\nname = \"uvdep\"\nversion = \"0.1.0\"\n[build-system]\nrequires = [\"setuptools\"]\nbuild-backend = \"setuptools.build_meta\"\n",
		"uvdep.py":       "NAME = 'uvdep'\n",
	})
	makeRemote(t, f.remotes, "acme/crabdep", map[string]string{
		"Cargo.toml":  "[package]\nname = \"crabdep\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
		"src/main.rs": "fn main() { println!(\"crabdep\"); }\n",
	})
	bigBare := makeRemote(t, f.remotes, "acme/big", map[string]string{"README.md": "big\n"})
	private := fakePrivateHost(t, f.remotes, tarball)
	t.Setenv("DEV_GH_TOKEN", "gh-token")
	gh := fakeGitHub(t, f.remotes, "gh-token")
	t.Cleanup(github.SetGitUpstream(gh.String()))
	publicURL, publicCert := fakePublicHost(t)

	require.NoError(t, os.WriteFile(f.orcYAML, []byte("data_dir: data\nworkflows_dir: defs\nplugins: { github: { api_url: \""+gh.String()+"\", token: env:DEV_GH_TOKEN, repos: [org/api], poll_interval: 1h } }\nproxies:\n  fakeprivate:\n    url: "+private.String()+"\n"+
		"    prepare: |\n      req.headers[\"Authorization\"] = \"Basic \" + btoa(\"x-access-token:"+privateToken+"\");\n"), 0o600))
	require.NoError(t, os.WriteFile(f.workerYAML, []byte("id: laptop\nroot: worker-root\nrepos: [org/api]\n"+
		"sandbox:\n  driver: firecracker\n  blocked_cidrs: [\"169.254.0.0/16\"]\n  proxies:\n    - { name: fakeprivate, hosts: ["+privateHost+"] }\n"), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(f.dir, "defs"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(f.dir, "defs", "tools.yaml"), []byte(fmt.Sprintf(vmToolsWorkflow, privateHost)), 0o600))

	code, out, errOut := f.run(t, "--start", "tools", "--input", "issue=ABC-2",
		"--input", "public_url="+publicURL, "--input", "public_ca="+base64.StdEncoding.EncodeToString(publicCert), "--exit")
	require.Contains(t, out, " success ", "code %d\nstdout:\n%s\nstderr:\n%s", code, out, errOut)
	// the pack of more than 50 MB arrived through the entrance and the CP
	require.NotEmpty(t, gitRun(t, bigBare, "rev-parse", "refs/heads/big-push"))
	require.Greater(t, dirSize(t, bigBare), int64(50<<20))
}

func dirSize(t *testing.T, dir string) int64 {
	t.Helper()
	var n int64
	require.NoError(t, filepath.Walk(dir, func(_ string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			n += info.Size()
		}
		return err
	}))
	return n
}
