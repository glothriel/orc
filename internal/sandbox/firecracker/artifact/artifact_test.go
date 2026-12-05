package artifact

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/klauspost/compress/zstd"
	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/stretchr/testify/require"
)

type fakeRegistry struct {
	srv       *httptest.Server
	blobs     map[string][]byte // digest -> bytes
	manifests map[string][]byte // tag or digest -> bytes
	blobGets  atomic.Int32
	requests  atomic.Int32
	user      string // expected basic user, if set
	sawUser   atomic.Value
}

func newRegistry(t *testing.T) *fakeRegistry {
	t.Helper()
	r := &fakeRegistry{blobs: map[string][]byte{}, manifests: map[string][]byte{}}
	r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.requests.Add(1)
		if u, _, ok := req.BasicAuth(); ok {
			r.sawUser.Store(u)
		}
		if r.user != "" {
			if u, _, ok := req.BasicAuth(); !ok || u != r.user {
				w.Header().Set("WWW-Authenticate", `Basic realm="test"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
		}
		parts := strings.Split(req.URL.Path, "/")
		last := parts[len(parts)-1]
		switch {
		case strings.Contains(req.URL.Path, "/manifests/"):
			m, ok := r.manifests[last]
			if !ok {
				http.NotFound(w, req)
				return
			}
			w.Header().Set("Content-Type", ocispec.MediaTypeImageManifest)
			w.Header().Set("Docker-Content-Digest", digest.FromBytes(m).String())
			_, _ = w.Write(m)
		case strings.Contains(req.URL.Path, "/blobs/"):
			r.blobGets.Add(1)
			b, ok := r.blobs[last]
			if !ok {
				http.NotFound(w, req)
				return
			}
			_, _ = w.Write(b)
		default:
			http.NotFound(w, req)
		}
	}))
	t.Cleanup(r.srv.Close)
	return r
}

func (r *fakeRegistry) host() string { return strings.TrimPrefix(r.srv.URL, "http://") }

func (r *fakeRegistry) addBlob(b []byte, mt string) ocispec.Descriptor {
	d := digest.FromBytes(b)
	r.blobs[d.String()] = b
	return ocispec.Descriptor{MediaType: mt, Digest: d, Size: int64(len(b))}
}

func (r *fakeRegistry) addManifest(t *testing.T, tag, artifactType string, layers ...ocispec.Descriptor) digest.Digest {
	t.Helper()
	cfg := r.addBlob([]byte("{}"), "application/vnd.oci.empty.v1+json")
	m, err := json.Marshal(ocispec.Manifest{
		MediaType: ocispec.MediaTypeImageManifest, ArtifactType: artifactType,
		Config: cfg, Layers: layers,
	})
	require.NoError(t, err)
	r.manifests[tag] = m
	d := digest.FromBytes(m)
	r.manifests[d.String()] = m
	return d
}

func zst(t *testing.T, b []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w, err := zstd.NewWriter(&buf)
	require.NoError(t, err)
	_, err = w.Write(b)
	require.NoError(t, err)
	require.NoError(t, w.Close())
	return buf.Bytes()
}

func puller(t *testing.T) *Puller {
	return &Puller{Cache: Cache{Dir: t.TempDir()}, PlainHTTP: true}
}

func TestRootfsPullAndCacheHit(t *testing.T) {
	reg := newRegistry(t)
	data := append(bytes.Repeat([]byte{0}, 1<<20), []byte("hello")...)
	data = append(data, bytes.Repeat([]byte{0}, 1<<20)...)
	d := reg.addManifest(t, "v1", TypeRootfs, reg.addBlob(zst(t, data), TypeRootfs))
	p := puller(t)
	ref := reg.host() + "/o/sandbox:v1"

	dir, err := p.Rootfs(t.Context(), ref)
	require.NoError(t, err)
	require.Equal(t, p.Cache.BlobDir(d), dir)
	got, err := os.ReadFile(filepath.Join(dir, FileRootfs))
	require.NoError(t, err)
	require.Equal(t, data, got)
	rec, err := os.ReadFile(p.Cache.refPath(ref))
	require.NoError(t, err)
	require.Equal(t, d.String()+"\n", string(rec))

	before := reg.blobGets.Load()
	dir2, err := p.Rootfs(t.Context(), ref)
	require.NoError(t, err)
	require.Equal(t, dir, dir2)
	require.Equal(t, before, reg.blobGets.Load())

	// by digest, cached: no request at all
	reqs := reg.requests.Load()
	_, err = p.Rootfs(t.Context(), reg.host()+"/o/sandbox@"+d.String())
	require.NoError(t, err)
	require.Equal(t, reqs, reg.requests.Load())
}

func TestRootfsSparse(t *testing.T) {
	reg := newRegistry(t)
	const size = 64 << 20
	data := make([]byte, size)
	_, err := rand.Read(data[:1<<20])
	require.NoError(t, err)
	reg.addManifest(t, "v1", TypeRootfs, reg.addBlob(zst(t, data), TypeRootfs))
	p := puller(t)
	dir, err := p.Rootfs(t.Context(), reg.host()+"/o/sandbox:v1")
	require.NoError(t, err)
	path := filepath.Join(dir, FileRootfs)
	fi, err := os.Stat(path)
	require.NoError(t, err)
	require.EqualValues(t, size, fi.Size())
	st, ok := fi.Sys().(*syscall.Stat_t)
	require.True(t, ok)
	require.Less(t, st.Blocks*512, int64(size/4), "file should be sparse")
}

func TestBootPull(t *testing.T) {
	reg := newRegistry(t)
	reg.addManifest(t, "v1", TypeBoot,
		reg.addBlob([]byte("kernel"), TypeKernel), reg.addBlob([]byte("initrd"), TypeBootrd))
	p := puller(t)
	dir, err := p.Boot(t.Context(), reg.host()+"/o/init:v1")
	require.NoError(t, err)
	b, err := os.ReadFile(filepath.Join(dir, FileKernel))
	require.NoError(t, err)
	require.Equal(t, "kernel", string(b))
	b, err = os.ReadFile(filepath.Join(dir, FileInitrd))
	require.NoError(t, err)
	require.Equal(t, "initrd", string(b))
}

func blobsEmpty(t *testing.T, p *Puller) {
	entries, _ := os.ReadDir(filepath.Join(p.Cache.Dir, "blobs"))
	require.Empty(t, entries)
}

func TestWrongTypeAndMissingLayers(t *testing.T) {
	reg := newRegistry(t)
	reg.addManifest(t, "bad", "application/other", reg.addBlob(zst(t, []byte("x")), TypeRootfs))
	reg.addManifest(t, "nolayer", TypeBoot, reg.addBlob([]byte("k"), TypeKernel))
	p := puller(t)
	_, err := p.Rootfs(t.Context(), reg.host()+"/o/g:bad")
	require.ErrorContains(t, err, "artifact type")
	_, err = p.Boot(t.Context(), reg.host()+"/o/i:nolayer")
	require.ErrorContains(t, err, "no "+TypeBootrd)
	blobsEmpty(t, p)
}

func TestDigestMismatchLeavesNothing(t *testing.T) {
	reg := newRegistry(t)
	layer := reg.addBlob(zst(t, []byte("good data")), TypeRootfs)
	reg.blobs[layer.Digest.String()] = zst(t, []byte("evil data"))
	reg.addManifest(t, "v1", TypeRootfs, layer)
	p := puller(t)
	_, err := p.Rootfs(t.Context(), reg.host()+"/o/g:v1")
	require.Error(t, err)
	blobsEmpty(t, p)
	_, err = os.Stat(p.Cache.refPath(reg.host() + "/o/g:v1"))
	require.True(t, os.IsNotExist(err))
}

func TestLocal(t *testing.T) {
	p := puller(t)
	_, err := p.Rootfs(t.Context(), "local:sandbox-rootfs")
	require.ErrorContains(t, err, "local:sandbox-rootfs")

	d := digest.FromString("x")
	require.NoError(t, os.MkdirAll(filepath.Join(p.Cache.Dir, "local"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(p.Cache.Dir, "local", "sandbox-rootfs"), []byte(d.String()+"\n"), 0o644))
	_, err = p.Rootfs(t.Context(), "local:sandbox-rootfs")
	require.Error(t, err) // directory missing

	require.NoError(t, os.MkdirAll(p.Cache.BlobDir(d), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(p.Cache.BlobDir(d), FileRootfs), nil, 0o644))
	dir, err := p.Rootfs(t.Context(), "local:sandbox-rootfs")
	require.NoError(t, err)
	require.Equal(t, p.Cache.BlobDir(d), dir)
}

func TestOffline(t *testing.T) {
	reg := newRegistry(t)
	d := reg.addManifest(t, "v1", TypeRootfs, reg.addBlob(zst(t, []byte("data")), TypeRootfs))
	p := puller(t)
	ref := reg.host() + "/o/g:v1"

	// no record, unreachable
	dead := httptest.NewServer(http.NotFoundHandler())
	deadHost := strings.TrimPrefix(dead.URL, "http://")
	dead.Close()
	_, err := p.Rootfs(t.Context(), deadHost+"/o/g:v1")
	require.ErrorContains(t, err, "no digest recorded")

	// record via the live registry, then go offline
	_, err = p.Rootfs(t.Context(), ref)
	require.NoError(t, err)
	require.NoError(t, os.Rename(p.Cache.refPath(ref), p.Cache.refPath(deadHost+"/o/g:v1")))
	dir, err := p.Rootfs(t.Context(), deadHost+"/o/g:v1")
	require.NoError(t, err)
	require.Equal(t, p.Cache.BlobDir(d), dir)
}

func TestAuthFromDockerConfig(t *testing.T) {
	reg := newRegistry(t)
	reg.user = "alice"
	reg.addManifest(t, "v1", TypeBoot,
		reg.addBlob([]byte("k"), TypeKernel), reg.addBlob([]byte("i"), TypeBootrd))
	cfgDir := t.TempDir()
	t.Setenv("DOCKER_CONFIG", cfgDir)
	p := puller(t)
	ref := reg.host() + "/o/i:v1"

	_, err := p.Boot(t.Context(), ref)
	require.Error(t, err) // unauthorized

	cfg := `{"auths":{"` + reg.host() + `":{"auth":"YWxpY2U6c2VjcmV0"}}}` // alice:secret
	require.NoError(t, os.WriteFile(filepath.Join(cfgDir, "config.json"), []byte(cfg), 0o600))
	_, err = p.Boot(t.Context(), ref)
	require.NoError(t, err)
}

func TestAuthFromCredentialHelper(t *testing.T) {
	reg := newRegistry(t)
	reg.user = "bob"
	reg.addManifest(t, "v1", TypeBoot,
		reg.addBlob([]byte("k"), TypeKernel), reg.addBlob([]byte("i"), TypeBootrd))
	bin := t.TempDir()
	script := "#!/bin/sh\ncat >/dev/null\necho '{\"Username\":\"bob\",\"Secret\":\"tok\"}'\n"
	require.NoError(t, os.WriteFile(filepath.Join(bin, "docker-credential-stub"), []byte(script), 0o755))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	cfgDir := t.TempDir()
	t.Setenv("DOCKER_CONFIG", cfgDir)
	cfg := `{"credHelpers":{"` + reg.host() + `":"stub"}}`
	require.NoError(t, os.WriteFile(filepath.Join(cfgDir, "config.json"), []byte(cfg), 0o600))

	p := puller(t)
	_, err := p.Boot(t.Context(), reg.host()+"/o/i:v1")
	require.NoError(t, err)
	require.Equal(t, "bob", reg.sawUser.Load())
}

// A 5xx is a registry outage: the recorded digest is used. A 4xx is an
// answer and fails.
func TestOfflineHTTPStatus(t *testing.T) {
	reg := newRegistry(t)
	d := reg.addManifest(t, "v1", TypeRootfs, reg.addBlob(zst(t, []byte("data")), TypeRootfs))
	p := puller(t)
	ref := reg.host() + "/o/g:v1"
	_, err := p.Rootfs(t.Context(), ref)
	require.NoError(t, err)

	for _, tc := range []struct {
		status int
		ok     bool
	}{{http.StatusServiceUnavailable, true}, {http.StatusNotFound, false}} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(tc.status)
		}))
		host := strings.TrimPrefix(srv.URL, "http://")
		require.NoError(t, os.Link(p.Cache.refPath(ref), p.Cache.refPath(host+"/o/g:v1")))
		dir, err := p.Rootfs(t.Context(), host+"/o/g:v1")
		srv.Close()
		if tc.ok {
			require.NoError(t, err, "status %d", tc.status)
			require.Equal(t, p.Cache.BlobDir(d), dir)
		} else {
			require.Error(t, err, "status %d", tc.status)
		}
	}
}
