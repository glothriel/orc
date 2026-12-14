// Package manifests reads repository manifests kept in the central config.
package manifests

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"orc/internal/core"
)

// Dir reads <root>/<org>/<repo>.yaml.
type Dir struct{ root string }

var _ core.CentralManifests = (*Dir)(nil)

// NewDir returns manifests stored under root.
func NewDir(root string) *Dir { return &Dir{root: root} }

func checkRepo(repo string) error {
	if err := core.CheckRepoPattern(repo); err != nil {
		return err
	}
	org, name, _ := strings.Cut(repo, "/")
	for _, p := range []string{org, name} {
		if strings.Contains(p, "*") || p == "." || p == ".." || strings.ContainsAny(p, `\`) {
			return fmt.Errorf("repository %q: expected org/name", repo)
		}
	}
	return nil
}

// Read implements core.CentralManifests.
func (d *Dir) Read(_ context.Context, repo string) ([]byte, bool, error) {
	if err := checkRepo(repo); err != nil {
		return nil, false, err
	}
	src, err := os.ReadFile(filepath.Join(d.root, filepath.FromSlash(repo)+".yaml"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("manifests: %w", err)
	}
	return src, true, nil
}

// List returns the repositories (org/name) that have a manifest, sorted.
// A missing directory is an empty list.
func (d *Dir) List() ([]string, error) {
	orgs, err := os.ReadDir(d.root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("manifests: %w", err)
	}
	var repos []string
	for _, o := range orgs {
		if !o.IsDir() {
			continue
		}
		files, err := os.ReadDir(filepath.Join(d.root, o.Name()))
		if err != nil {
			return nil, fmt.Errorf("manifests: %w", err)
		}
		for _, f := range files {
			if name, ok := strings.CutSuffix(f.Name(), ".yaml"); ok && !f.IsDir() {
				repos = append(repos, o.Name()+"/"+name)
			}
		}
	}
	sort.Strings(repos)
	return repos, nil
}
