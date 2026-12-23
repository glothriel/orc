package core

import (
	"context"
	"fmt"
	"path"
	"sort"
	"strings"
)

const (
	// MaxCaches is the most caches a sandbox has, counted over every cache
	// attached to it: Firecracker runs out of interrupts above about 15 extra
	// drives, and this leaves a reserve.
	MaxCaches = 8
	// CacheFullPercent is the filled share of a cache's filesystem above
	// which a disk is discarded at release instead of returned to the pool.
	CacheFullPercent = 80
)

// ValidCacheName reports whether s is a cache name: a slug with the rules of
// an image name (lowercase letters, digits and -, at most 31 characters).
func ValidCacheName(s string) bool { return ValidImageName(s) }

// cachePath is a cache path split into its kind (absolute, home or relative)
// and the cleaned components, for the overlap check.
type cachePath struct {
	kind  string
	parts []string
}

func (p cachePath) key() string { return p.kind + ":" + strings.Join(p.parts, "/") }

// parseCachePath checks one path and returns its cleaned form. A path is
// absolute ("/..."), in the home of the build user ("~" or "~/...") or
// relative to the working directory of the node; it has no `.git` component
// and a relative one does not leave the working directory.
func parseCachePath(p string) (cachePath, error) {
	var out cachePath
	rest := p
	switch {
	case p == "":
		return out, fmt.Errorf("path is empty")
	case strings.HasPrefix(p, "/"):
		out.kind = "abs"
	case p == "~" || strings.HasPrefix(p, "~/"):
		out.kind, rest = "home", strings.TrimPrefix(p, "~")
	case strings.HasPrefix(p, "~"):
		return out, fmt.Errorf("path %q: only ~ and ~/... name the home", p)
	default:
		out.kind = "rel"
	}
	for _, c := range strings.Split(rest, "/") {
		if c == ".git" {
			return out, fmt.Errorf("path %q has a .git component", p)
		}
	}
	clean := path.Clean("/" + rest)
	if out.kind == "rel" {
		clean = path.Clean(rest)
		if clean == ".." || strings.HasPrefix(clean, "../") {
			return out, fmt.Errorf("path %q leaves the working directory", p)
		}
		if clean == "." {
			return out, fmt.Errorf("path %q is the working directory itself", p)
		}
	}
	if clean != "/" && clean != "." {
		out.parts = strings.Split(strings.TrimPrefix(clean, "/"), "/")
	}
	return out, nil
}

// ValidateCaches checks the caches of a job (name -> path): at most
// MaxCaches, valid names, non-empty paths without a `.git` component, no two
// names with the same path and no path inside another. It is pure: files and
// symlinks are the worker's to check. Errors name the cache.
func ValidateCaches(caches map[string]string) error {
	if len(caches) > MaxCaches {
		return fmt.Errorf("%d caches, the limit is %d", len(caches), MaxCaches)
	}
	names := make([]string, 0, len(caches))
	for n := range caches {
		names = append(names, n)
	}
	sort.Strings(names)
	parsed := map[string]cachePath{}
	for _, n := range names {
		if !ValidCacheName(n) {
			return fmt.Errorf("cache %q is not a cache name (lowercase letters, digits and -, at most 31 characters)", n)
		}
		p, err := parseCachePath(caches[n])
		if err != nil {
			return fmt.Errorf("cache %q: %w", n, err)
		}
		parsed[n] = p
	}
	for i, a := range names {
		for _, b := range names[i+1:] {
			pa, pb := parsed[a], parsed[b]
			if pa.kind != pb.kind {
				continue
			}
			switch {
			case pa.key() == pb.key():
				return fmt.Errorf("caches %q and %q have the same path %q", a, b, caches[a])
			case hasPrefixParts(pa.parts, pb.parts), hasPrefixParts(pb.parts, pa.parts):
				return fmt.Errorf("caches %q and %q overlap: %q and %q", a, b, caches[a], caches[b])
			}
		}
	}
	return nil
}

func hasPrefixParts(s, prefix []string) bool {
	if len(prefix) > len(s) {
		return false
	}
	for i := range prefix {
		if s[i] != prefix[i] {
			return false
		}
	}
	return true
}

type cachesKey struct{}

// WithCaches returns a context that carries the caches of the job (cache name
// -> path), which the workspace mounts in the sandbox.
func WithCaches(ctx context.Context, caches map[string]string) context.Context {
	return context.WithValue(ctx, cachesKey{}, caches)
}

// CachesOf returns the caches WithCaches stored in ctx.
func CachesOf(ctx context.Context) map[string]string {
	c, _ := ctx.Value(cachesKey{}).(map[string]string)
	return c
}
