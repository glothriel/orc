package reference

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
)

// Generate returns every generated file of docs/: the reference pages and
// SUMMARY.md. docs is the docs/ directory the hand-written pages are read from.
func Generate(d Dump, docs fs.FS) ([]File, error) {
	files, err := Render(d)
	if err != nil {
		return nil, err
	}
	nav, err := Navigation(files, docs)
	if err != nil {
		return nil, err
	}
	files = append(files, File{Path: SummaryPath, Content: nav})
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	return files, nil
}

// Stale returns the files of dir that differ from files, are missing, or are
// extra pages under docs/reference/, sorted.
func Stale(dir string, files []File) ([]string, error) {
	want := map[string]bool{}
	var stale []string
	for _, f := range files {
		want[f.Path] = true
		got, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(f.Path)))
		if err != nil || string(got) != f.Content {
			stale = append(stale, f.Path)
		}
	}
	extra, err := extraFiles(dir, want)
	if err != nil {
		return nil, err
	}
	stale = append(stale, extra...)
	sort.Strings(stale)
	return stale, nil
}

func extraFiles(dir string, want map[string]bool) ([]string, error) {
	var extra []string
	root := filepath.Join(dir, RefDir)
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return fmt.Errorf("relative path of %s: %w", p, err)
		}
		if rel = filepath.ToSlash(rel); !want[rel] {
			extra = append(extra, rel)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list %s: %w", root, err)
	}
	return extra, nil
}

// Write writes files into dir and removes the extra files under
// docs/reference/. It returns the paths it changed.
func Write(dir string, files []File) ([]string, error) {
	stale, err := Stale(dir, files)
	if err != nil {
		return nil, err
	}
	content := map[string]string{}
	for _, f := range files {
		content[f.Path] = f.Content
	}
	for _, p := range stale {
		full := filepath.Join(dir, filepath.FromSlash(p))
		c, ok := content[p]
		if !ok {
			if err := os.Remove(full); err != nil {
				return nil, fmt.Errorf("remove %s: %w", p, err)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return nil, fmt.Errorf("write %s: %w", p, err)
		}
		if err := os.WriteFile(full, []byte(c), 0o644); err != nil {
			return nil, fmt.Errorf("write %s: %w", p, err)
		}
	}
	return stale, nil
}
