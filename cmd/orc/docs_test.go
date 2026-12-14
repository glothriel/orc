package main

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/reference"
)

const repoRoot = "../.."

func TestDocsDump(t *testing.T) {
	var out, errOut bytes.Buffer
	require.NoError(t, newApp(&out, &errOut).Run([]string{"orc", "docs", "dump"}))
	var d reference.Dump
	require.NoError(t, json.Unmarshal(out.Bytes(), &d))
	require.Equal(t, reference.Version, d.Version)
	require.Equal(t, "core", d.Entries[0].Name)
	names := map[string]bool{}
	for _, e := range d.Entries[1:] {
		names[e.Name] = true
	}
	for _, p := range bundledPlugins() {
		require.True(t, names[p.Name()], p.Name())
	}
}

// copyDocs copies docs/ into dir, resolving the agents.md symlink.
func copyDocs(t *testing.T, dir string) {
	t.Helper()
	src := filepath.Join(repoRoot, "docs")
	require.NoError(t, filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(dir, rel), 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dir, rel), b, 0o644)
	}))
}

func TestDocsGenerateWritesAndChecks(t *testing.T) {
	dir := t.TempDir()
	copyDocs(t, dir)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "reference", "stray.md"), []byte("# x\n"), 0o644))
	var out, errOut bytes.Buffer
	err := newApp(&out, &errOut).Run([]string{"orc", "docs", "generate", "--check", "--out", dir})
	require.Error(t, err)
	require.Contains(t, errOut.String(), "stale: reference/stray.md")

	out.Reset()
	require.NoError(t, newApp(&out, &errOut).Run([]string{"orc", "docs", "generate", "--out", dir}))
	require.NoFileExists(t, filepath.Join(dir, "reference", "stray.md"))
	require.NoError(t, newApp(&out, &errOut).Run([]string{"orc", "docs", "generate", "--check", "--out", dir}))
}

// TestDocsGeneratedAreFresh fails when the committed generated files of
// docs/ differ from what `orc docs generate` writes.
func TestDocsGeneratedAreFresh(t *testing.T) {
	docs := filepath.Join(repoRoot, "docs")
	files, err := generateDocs(docs)
	require.NoError(t, err)
	stale, err := reference.Stale(docs, files)
	require.NoError(t, err)
	require.Empty(t, stale, "stale generated files; run `make docs-gen`")
}

var (
	mdLink    = regexp.MustCompile(`\]\(([^)\s]+)\)`)
	fenceRe   = regexp.MustCompile("(?s)```.*?```")
	inlineRe  = regexp.MustCompile("`[^`\n]*`")
	headingRe = regexp.MustCompile(`(?m)^#{1,6}\s+(.+?)\s*#*\s*$`)
)

const portal = "https://glothriel.github.io/orc/"

// stripCode removes fenced blocks and inline code, which may hold link-like text.
func stripCode(s string) string {
	return inlineRe.ReplaceAllString(fenceRe.ReplaceAllString(s, ""), "")
}

// headingID is mdBook's heading id: lowercase, letters digits - and _ kept,
// spaces to -, other punctuation dropped.
func headingID(h string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(h)) {
		switch {
		case r == ' ':
			b.WriteByte('-')
		case r == '-' || r == '_' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z', r > 127:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// anchors returns the heading ids of a markdown file; a repeated id gets -1, -2.
func anchors(t *testing.T, file string) map[string]bool {
	t.Helper()
	b, err := os.ReadFile(file)
	require.NoError(t, err)
	ids := map[string]bool{}
	count := map[string]int{}
	for _, m := range headingRe.FindAllStringSubmatch(fenceRe.ReplaceAllString(string(b), ""), -1) {
		text := strings.NewReplacer("`", "", "*", "").Replace(m[1])
		id := headingID(text)
		if n := count[id]; n > 0 {
			ids[id+"-"+string(rune('0'+n))] = true
		} else {
			ids[id] = true
		}
		count[id]++
	}
	return ids
}

// checkLink resolves target as written in file (a path from the repository
// root): the file, and the heading when there is an anchor.
func checkLink(t *testing.T, file, target string) {
	t.Helper()
	frag := ""
	if i := strings.Index(target, "#"); i >= 0 {
		target, frag = target[:i], target[i+1:]
	}
	resolved := file
	if target != "" {
		if rest, ok := strings.CutPrefix(target, portal); ok {
			target = "docs/" + rest
			resolved = filepath.FromSlash(target)
		} else {
			resolved = filepath.Join(filepath.Dir(file), filepath.FromSlash(target))
		}
		if base, ok := strings.CutSuffix(resolved, ".html"); ok {
			resolved = base + ".md"
		}
		if strings.HasSuffix(target, "/") {
			resolved = filepath.Join(resolved, "README.md")
		}
		_, err := os.Stat(filepath.Join(repoRoot, resolved))
		require.NoError(t, err, "%s: link %s does not resolve to %s", file, target, resolved)
	}
	if frag != "" && strings.HasSuffix(resolved, ".md") {
		require.True(t, anchors(t, filepath.Join(repoRoot, resolved))[frag],
			"%s: %s has no heading with the id %q", file, resolved, frag)
	}
}

func linksOf(t *testing.T, file string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(repoRoot, file))
	require.NoError(t, err)
	var out []string
	for _, m := range mdLink.FindAllStringSubmatch(stripCode(string(b)), -1) {
		out = append(out, m[1])
	}
	return out
}

func external(l string) bool {
	return strings.Contains(l, "://") && !strings.HasPrefix(l, portal) || strings.HasPrefix(l, "mailto:")
}

// TestDocsLinks resolves every relative link under docs/ (files and heading
// anchors) and the docs links of README.md, ARCHITECTURE.md and
// internal/nodes/orc.md.
func TestDocsLinks(t *testing.T) {
	var pages []string
	require.NoError(t, filepath.WalkDir(filepath.Join(repoRoot, "docs"), func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.HasSuffix(p, ".md") {
			rel, _ := filepath.Rel(repoRoot, p)
			pages = append(pages, rel)
		}
		return nil
	}))
	require.NotEmpty(t, pages)
	for _, p := range pages {
		if path.Base(p) == "SUMMARY.md" {
			continue // its entries are checked by the generator
		}
		for _, l := range linksOf(t, p) {
			if !external(l) {
				checkLink(t, p, l)
			}
		}
	}
	for _, p := range []string{"README.md", "ARCHITECTURE.md", "internal/nodes/orc.md"} {
		for _, l := range linksOf(t, p) {
			if external(l) {
				continue
			}
			if strings.HasPrefix(l, portal) || strings.HasPrefix(l, "docs/") || strings.HasPrefix(l, "#") {
				checkLink(t, p, l)
			}
		}
	}
}
