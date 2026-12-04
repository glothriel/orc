// Package artifact resolves the sandbox rootfs and boot OCI artifacts to digest-keyed
// directories in a local cache, pulling them from a registry when needed.
//
// Layout of the cache directory:
//
//	blobs/<algo>-<hex>/   the files of one artifact digest
//	refs/<escaped ref>    the last digest a tag resolved to
//	local/<name>          a digest line written by build scripts (local:<name>)
package artifact

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/klauspost/compress/zstd"
	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"oras.land/oras-go/v2/content"
	"oras.land/oras-go/v2/errdef"
	"oras.land/oras-go/v2/registry"
	"oras.land/oras-go/v2/registry/remote"
	"oras.land/oras-go/v2/registry/remote/auth"
	"oras.land/oras-go/v2/registry/remote/credentials"
	"oras.land/oras-go/v2/registry/remote/errcode"
	"oras.land/oras-go/v2/registry/remote/retry"
)

// Media types of the artifacts.
const (
	TypeRootfs = "application/vnd.orc.sandbox.rootfs.v1.ext4+zstd"
	TypeBoot   = "application/vnd.orc.sandbox.boot.v1"
	TypeKernel = "application/vnd.orc.sandbox.kernel.v1"
	TypeBootrd = "application/vnd.orc.sandbox.initrd.v1"
)

// File names inside a digest directory.
const (
	FileRootfs = "rootfs.ext4"
	FileKernel = "vmlinux"
	FileInitrd = "initrd.cpio"
)

const localPrefix = "local:"

// Cache is the artifact cache directory.
type Cache struct{ Dir string }

// BlobDir is the directory of a digest.
func (c Cache) BlobDir(d digest.Digest) string {
	return filepath.Join(c.Dir, "blobs", d.Algorithm().String()+"-"+d.Encoded())
}

func (c Cache) refPath(ref string) string {
	return filepath.Join(c.Dir, "refs", url.PathEscape(ref))
}

// Puller resolves references and fills the cache.
type Puller struct {
	Cache  Cache
	Logger *slog.Logger
	// PlainHTTP talks HTTP to the registry (tests).
	PlainHTTP bool
}

// Rootfs returns the directory holding rootfs.ext4 for ref.
func (p *Puller) Rootfs(ctx context.Context, ref string) (string, error) {
	return p.resolve(ctx, ref, FileRootfs, p.pullRootfs)
}

// Boot returns the directory holding vmlinux and initrd.cpio for ref.
func (p *Puller) Boot(ctx context.Context, ref string) (string, error) {
	return p.resolve(ctx, ref, FileKernel, p.pullBoot)
}

type pullFunc func(ctx context.Context, repo *remote.Repository, manifest []byte, dir string) error

func (p *Puller) log() *slog.Logger {
	if p.Logger != nil {
		return p.Logger
	}
	return slog.Default()
}

func (p *Puller) resolve(ctx context.Context, ref, marker string, pull pullFunc) (string, error) {
	if name, ok := strings.CutPrefix(ref, localPrefix); ok {
		return p.local(name, marker)
	}
	parsed, err := registry.ParseReference(ref)
	if err != nil {
		return "", fmt.Errorf("artifact reference %q: %w", ref, err)
	}
	if parsed.Reference == "" {
		parsed.Reference = "latest"
		ref += ":latest"
	}
	if d, err := parsed.Digest(); err == nil {
		dir := p.Cache.BlobDir(d)
		if exists(filepath.Join(dir, marker)) {
			return dir, nil
		}
		return p.fetch(ctx, parsed, d, pull)
	}

	repo, err := p.repository(parsed)
	if err != nil {
		return "", err
	}
	desc, err := repo.Resolve(ctx, parsed.Reference)
	if err != nil {
		return p.offline(ref, marker, err)
	}
	dir := p.Cache.BlobDir(desc.Digest)
	if !exists(filepath.Join(dir, marker)) {
		if dir, err = p.fetch(ctx, parsed, desc.Digest, pull); err != nil {
			return "", err
		}
	}
	if err := writeFileAtomic(p.Cache.refPath(ref), []byte(desc.Digest.String()+"\n")); err != nil {
		return "", err
	}
	return dir, nil
}

// offline serves a recorded digest when the registry cannot be reached.
func (p *Puller) offline(ref, marker string, cause error) (string, error) {
	var herr *errcode.ErrorResponse
	if errors.Is(cause, errdef.ErrNotFound) || (errors.As(cause, &herr) && herr.StatusCode < 500) { // the registry answered (4xx); a 5xx is an outage
		return "", fmt.Errorf("resolve %s: %w", ref, cause)
	}
	d, err := readDigest(p.Cache.refPath(ref))
	if err != nil {
		return "", fmt.Errorf("resolve %s: registry unreachable and no digest recorded in %s: %w", ref, p.Cache.Dir, cause)
	}
	dir := p.Cache.BlobDir(d)
	if !exists(filepath.Join(dir, marker)) {
		return "", fmt.Errorf("resolve %s: registry unreachable and %s is not cached: %w", ref, dir, cause)
	}
	p.log().Warn("registry unreachable, using the recorded digest", "ref", ref, "digest", d.String(), "error", cause.Error())
	return dir, nil
}

func (p *Puller) local(name, marker string) (string, error) {
	path := filepath.Join(p.Cache.Dir, "local", name)
	d, err := readDigest(path)
	if err != nil {
		return "", fmt.Errorf("local:%s: %w (build it with images/firecracker/build.sh)", name, err)
	}
	dir := p.Cache.BlobDir(d)
	if !exists(filepath.Join(dir, marker)) {
		return "", fmt.Errorf("local:%s: %s has no %s", name, dir, marker)
	}
	return dir, nil
}

func (p *Puller) repository(ref registry.Reference) (*remote.Repository, error) {
	repo, err := remote.NewRepository(ref.Registry + "/" + ref.Repository)
	if err != nil {
		return nil, fmt.Errorf("artifact repository: %w", err)
	}
	repo.PlainHTTP = p.PlainHTTP
	store, err := credentials.NewStoreFromDocker(credentials.StoreOptions{})
	if err != nil {
		return nil, fmt.Errorf("docker config: %w", err)
	}
	repo.Client = &auth.Client{
		Client:     retry.DefaultClient,
		Cache:      auth.NewCache(),
		Credential: credentials.Credential(store),
	}
	return repo, nil
}

// fetch pulls the manifest of d into a temp directory and renames it into place.
func (p *Puller) fetch(ctx context.Context, ref registry.Reference, d digest.Digest, pull pullFunc) (string, error) {
	repo, err := p.repository(ref)
	if err != nil {
		return "", err
	}
	desc, rc, err := repo.FetchReference(ctx, d.String())
	if err != nil {
		return "", fmt.Errorf("fetch manifest %s: %w", d, err)
	}
	defer func() { _ = rc.Close() }()
	manifest, err := content.ReadAll(rc, desc)
	if err != nil {
		return "", fmt.Errorf("read manifest %s: %w", d, err)
	}
	dest := p.Cache.BlobDir(d)
	blobs := filepath.Dir(dest)
	if err := os.MkdirAll(blobs, 0o755); err != nil {
		return "", fmt.Errorf("create cache: %w", err)
	}
	tmp, err := os.MkdirTemp(blobs, ".tmp-")
	if err != nil {
		return "", fmt.Errorf("create temp dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	if err := pull(ctx, repo, manifest, tmp); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, dest); err != nil {
		// a concurrent pull of the same digest won the rename
		if exists(dest) {
			return dest, nil
		}
		return "", fmt.Errorf("place %s: %w", dest, err)
	}
	return dest, nil
}

func parseManifest(manifest []byte, artifactType string, layerTypes ...string) (ocispec.Manifest, error) {
	var m ocispec.Manifest
	if err := json.Unmarshal(manifest, &m); err != nil {
		return m, fmt.Errorf("parse manifest: %w", err)
	}
	got := m.ArtifactType
	if got == "" {
		got = m.Config.MediaType
	}
	if got != artifactType {
		return m, fmt.Errorf("artifact type is %q, want %q", got, artifactType)
	}
	for _, lt := range layerTypes {
		if layerOf(m, lt) == nil {
			return m, fmt.Errorf("manifest has no %s layer", lt)
		}
	}
	return m, nil
}

func layerOf(m ocispec.Manifest, mediaType string) *ocispec.Descriptor {
	for i := range m.Layers {
		if m.Layers[i].MediaType == mediaType {
			return &m.Layers[i]
		}
	}
	return nil
}

func (p *Puller) pullRootfs(ctx context.Context, repo *remote.Repository, manifest []byte, dir string) error {
	m, err := parseManifest(manifest, TypeRootfs, TypeRootfs)
	if err != nil {
		return err
	}
	layer := layerOf(m, TypeRootfs)
	rc, err := repo.Fetch(ctx, *layer)
	if err != nil {
		return fmt.Errorf("fetch rootfs layer: %w", err)
	}
	defer func() { _ = rc.Close() }()
	vr := content.NewVerifyReader(rc, *layer)
	zr, err := zstd.NewReader(vr)
	if err != nil {
		return fmt.Errorf("zstd: %w", err)
	}
	defer zr.Close()
	out, err := os.Create(filepath.Join(dir, FileRootfs))
	if err != nil {
		return fmt.Errorf("create rootfs: %w", err)
	}
	defer func() { _ = out.Close() }()
	if err := copySparse(out, zr); err != nil {
		return fmt.Errorf("write rootfs: %w", err)
	}
	// make sure the whole layer was read so the digest check runs
	if _, err := io.Copy(io.Discard, vr); err != nil {
		return fmt.Errorf("rootfs layer: %w", err)
	}
	if err := vr.Verify(); err != nil {
		return fmt.Errorf("rootfs layer: %w", err)
	}
	if err := out.Close(); err != nil {
		return fmt.Errorf("close rootfs: %w", err)
	}
	return nil
}

func (p *Puller) pullBoot(ctx context.Context, repo *remote.Repository, manifest []byte, dir string) error {
	m, err := parseManifest(manifest, TypeBoot, TypeKernel, TypeBootrd)
	if err != nil {
		return err
	}
	for typ, name := range map[string]string{TypeKernel: FileKernel, TypeBootrd: FileInitrd} {
		if err := fetchFile(ctx, repo, *layerOf(m, typ), filepath.Join(dir, name)); err != nil {
			return err
		}
	}
	return nil
}

func fetchFile(ctx context.Context, repo *remote.Repository, layer ocispec.Descriptor, path string) error {
	rc, err := repo.Fetch(ctx, layer)
	if err != nil {
		return fmt.Errorf("fetch %s: %w", filepath.Base(path), err)
	}
	defer func() { _ = rc.Close() }()
	vr := content.NewVerifyReader(rc, layer)
	f, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("create %s: %w", filepath.Base(path), err)
	}
	defer func() { _ = f.Close() }()
	if _, err := io.Copy(f, vr); err != nil {
		return fmt.Errorf("write %s: %w", filepath.Base(path), err)
	}
	if err := vr.Verify(); err != nil {
		return fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close %s: %w", filepath.Base(path), err)
	}
	return nil
}

const sparseBlock = 64 * 1024

// copySparse copies r to f, seeking over all-zero blocks, and truncates f to
// the full size so a trailing hole keeps its length.
func copySparse(f *os.File, r io.Reader) error {
	buf := make([]byte, sparseBlock)
	zero := make([]byte, sparseBlock)
	var size int64
	for {
		n, err := io.ReadFull(r, buf)
		if n > 0 {
			if bytes.Equal(buf[:n], zero[:n]) {
				if _, serr := f.Seek(int64(n), io.SeekCurrent); serr != nil {
					return fmt.Errorf("seek: %w", serr)
				}
			} else if _, werr := f.Write(buf[:n]); werr != nil {
				return fmt.Errorf("write: %w", werr)
			}
			size += int64(n)
		}
		if err == io.EOF || errors.Is(err, io.ErrUnexpectedEOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read: %w", err)
		}
	}
	if err := f.Truncate(size); err != nil {
		return fmt.Errorf("truncate: %w", err)
	}
	return nil
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func readDigest(path string) (digest.Digest, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	d, err := digest.Parse(strings.TrimSpace(string(b)))
	if err != nil {
		return "", fmt.Errorf("%s: %w", path, err)
	}
	return d, nil
}

func writeFileAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create %s: %w", filepath.Dir(path), err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-")
	if err != nil {
		return fmt.Errorf("create temp: %w", err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("record %s: %w", path, err)
	}
	return nil
}
