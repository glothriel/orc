package js

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// TestSuffix is the name ending of a test file; other .js files are shared
// modules.
const TestSuffix = ".test.js"

// Discover returns the absolute paths of the *.test.js files under paths
// (files as given, directories recursively), sorted and without
// duplicates. Other files are ignored; a missing path is an error.
func Discover(paths []string) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	add := func(p string) {
		if strings.HasSuffix(p, TestSuffix) && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	for _, p := range paths {
		abs, err := filepath.Abs(p)
		if err != nil {
			return nil, fmt.Errorf("test path %s: %w", p, err)
		}
		info, err := os.Stat(abs)
		if err != nil {
			return nil, fmt.Errorf("test path %s: %w", p, err)
		}
		if !info.IsDir() {
			add(abs)
			continue
		}
		err = filepath.WalkDir(abs, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !d.IsDir() {
				add(path)
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("test path %s: %w", p, err)
		}
	}
	sort.Strings(out)
	return out, nil
}

// Root returns the deepest directory containing all paths (a file counts as
// its directory): the root outside which require does not reach.
func Root(paths []string) (string, error) {
	var root string
	for i, p := range paths {
		abs, err := filepath.Abs(p)
		if err != nil {
			return "", fmt.Errorf("test path %s: %w", p, err)
		}
		if info, err := os.Stat(abs); err == nil && !info.IsDir() {
			abs = filepath.Dir(abs)
		}
		if i == 0 {
			root = abs
			continue
		}
		for !within(root, abs) {
			root = filepath.Dir(root)
		}
	}
	if root == "" {
		return "", fmt.Errorf("no test path")
	}
	return root, nil
}

// within reports whether path is dir or below it.
func within(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
