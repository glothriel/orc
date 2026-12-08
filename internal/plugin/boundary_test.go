package plugin

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

// TestOnlyCmdImportsIntegrations enforces the Plugins rule of AGENTS.md:
// code under internal/ outside internal/integrations never imports a
// vendor package; only cmd/ wires them. Test files are exempt: they may
// use the vendor fakes.
func TestOnlyCmdImportsIntegrations(t *testing.T) {
	const prefix = "orc/internal/integrations"
	root := filepath.Join("..", "..", "internal")
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		if strings.HasPrefix(filepath.ToSlash(rel), "integrations/") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, imp := range f.Imports {
			p := strings.Trim(imp.Path.Value, `"`)
			if p == prefix || strings.HasPrefix(p, prefix+"/") {
				t.Errorf("%s imports %s: only cmd/ may import internal/integrations", filepath.ToSlash(path), p)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
