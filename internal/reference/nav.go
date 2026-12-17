package reference

import (
	"errors"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strconv"
	"strings"
)

// SummaryPath is the navigation file of the portal, relative to docs/.
const SummaryPath = "SUMMARY.md"

type navItem struct {
	path  string
	depth int
}

type navKind int

const (
	// navMigrations lists docs/migrations/*.md, sorted by version.
	navMigrations navKind = iota + 1
	// navReference lists the generated reference pages after the items.
	navReference
)

type navSection struct {
	title string
	kind  navKind
	items []navItem
}

// prefixPages are the chapters before the first section.
func prefixPages() []string { return []string{"quickstart.md"} }

// handwritten is the one ordered list of the hand-written pages of the
// portal. A page that is migrated to a generated one leaves this list.
// docs/reference/ (generated) and docs/plans/ (design notes) are exempt;
// migrations come by glob.
func handwritten() []navSection {
	return []navSection{
		{title: "Setup", items: []navItem{
			{"setup/dev.md", 0},
			{"setup/cp-and-workers.md", 0},
			{"setup/agents.md", 0},
			{"setup/sandboxes.md", 0},
			{"configuration.md", 0},
		}},
		{title: "Integrations", items: []navItem{
			{"plugins.md", 0},
		}},
		{title: "Writing workflows", items: []navItem{
			{"workflows.md", 0},
			{"testing.md", 0},
			{"skills.md", 0},
			{"capabilities/README.md", 0},
			{"manifest.md", 0},
		}},
		{title: "Reference", kind: navReference, items: []navItem{
			{"agents.md", 0},
		}},
		{title: "Migrations", kind: navMigrations},
	}
}

// exempt are the directories of docs/ that are not in the navigation.
func exempt() []string { return []string{RefDir + "/", "plans/"} }

// Navigation returns the content of docs/SUMMARY.md: the hand-written list,
// the migrations by glob and the generated pages. docs is the docs/
// directory; titles come from the first H1 of a page. It fails for a listed
// file that is missing and for a .md that is neither listed, generated nor
// exempt.
func Navigation(generated []File, docs fs.FS) (string, error) {
	listed := map[string]bool{SummaryPath: true}
	var errs []error
	title := func(p string, content func() ([]byte, error)) string {
		b, err := content()
		if err != nil {
			errs = append(errs, fmt.Errorf("%s is listed but cannot be read: %w", p, err))
			return p
		}
		t, ok := firstH1(string(b))
		if !ok {
			errs = append(errs, fmt.Errorf("%s has no H1 title", p))
			return p
		}
		return t
	}
	fromDocs := func(p string) string {
		return title(p, func() ([]byte, error) { return fs.ReadFile(docs, p) })
	}
	var b strings.Builder
	b.WriteString(generatedNote)
	b.WriteString("# Summary\n\n")
	for _, p := range prefixPages() {
		listed[p] = true
		fmt.Fprintf(&b, "[%s](%s)\n\n", fromDocs(p), p)
	}
	item := func(it navItem, t string) {
		fmt.Fprintf(&b, "%s- [%s](%s)\n", strings.Repeat("  ", it.depth), t, it.path)
	}
	for _, s := range handwritten() {
		fmt.Fprintf(&b, "# %s\n\n", s.title)
		for _, it := range s.items {
			if listed[it.path] {
				errs = append(errs, fmt.Errorf("%s is listed twice", it.path))
			}
			listed[it.path] = true
			item(it, fromDocs(it.path))
		}
		switch s.kind {
		case navMigrations:
			ms, err := migrations(docs)
			if err != nil {
				return "", err
			}
			for _, m := range ms {
				listed[m] = true
				item(navItem{m, 0}, fromDocs(m))
			}
		case navReference:
			for _, f := range navReferenceFiles(generated) {
				t, _ := firstH1(f.Content)
				item(navItem{f.Path, f.depth}, t)
			}
		}
		b.WriteString("\n")
	}
	if err := fs.WalkDir(docs, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			for _, e := range exempt() {
				if p+"/" == e {
					return fs.SkipDir
				}
			}
			return nil
		}
		if strings.HasSuffix(p, ".md") && !listed[p] {
			errs = append(errs, fmt.Errorf("%s is not listed in the navigation (add it to the list in internal/reference/nav.go)", p))
		}
		return nil
	}); err != nil {
		return "", fmt.Errorf("walk docs: %w", err)
	}
	if len(errs) > 0 {
		return "", errors.Join(errs...)
	}
	return strings.TrimRight(b.String(), "\n") + "\n", nil
}

type navFile struct {
	File
	depth int
}

// navReferenceFiles returns the generated pages in navigation order: each
// kind's index, then its pages.
func navReferenceFiles(files []File) []navFile {
	var out []navFile
	for _, dir := range []string{nodesDir, eventsDir, capsDir, configDir, pluginsDir} {
		var rest []File
		for _, f := range files {
			if path.Dir(f.Path) != dir {
				continue
			}
			if path.Base(f.Path) == "README.md" {
				out = append(out, navFile{f, 0})
			} else {
				rest = append(rest, f)
			}
		}
		for _, f := range rest {
			out = append(out, navFile{f, 1})
		}
	}
	for _, f := range files {
		if f.Path == corePath {
			out = append(out, navFile{f, 0})
		}
	}
	return out
}

func firstH1(s string) (string, bool) {
	for _, l := range strings.Split(s, "\n") {
		if t, ok := strings.CutPrefix(l, "# "); ok {
			return strings.TrimSpace(t), true
		}
	}
	return "", false
}

// migrations returns docs/migrations/*.md sorted by version.
func migrations(docs fs.FS) ([]string, error) {
	ms, err := fs.Glob(docs, "migrations/*.md")
	if err != nil {
		return nil, fmt.Errorf("glob migrations: %w", err)
	}
	sort.Slice(ms, func(i, j int) bool {
		a, b := versionOf(ms[i]), versionOf(ms[j])
		for k := 0; k < len(a) && k < len(b); k++ {
			if a[k] != b[k] {
				return a[k] < b[k]
			}
		}
		return ms[i] < ms[j]
	})
	return ms, nil
}

// versionOf parses migrations/v0.10.0.md into [0 10 0].
func versionOf(p string) []int {
	s := strings.TrimSuffix(strings.TrimPrefix(path.Base(p), "v"), ".md")
	var v []int
	for _, part := range strings.Split(s, ".") {
		n, err := strconv.Atoi(part)
		if err != nil {
			return nil
		}
		v = append(v, n)
	}
	return v
}
