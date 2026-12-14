package skill

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadDir(t *testing.T) {
	dir := t.TempDir()
	must(t, os.MkdirAll(filepath.Join(dir, "sub"), 0o755))
	must(t, os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\ndescription: d\n---\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(dir, "sub", "a.txt"), []byte("a"), 0o644))
	s, err := LoadDir("my-skill", dir)
	if err != nil {
		t.Fatal(err)
	}
	if s.Name != "my-skill" || s.Files["sub/a.txt"] != "a" || len(s.Files) != 2 {
		t.Fatalf("%+v", s)
	}
}

func TestLoadDirErrors(t *testing.T) {
	dir := t.TempDir()
	must(t, os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("hi"), 0o644))
	if _, err := LoadDir("s", dir); err == nil {
		t.Fatal("want description error")
	}
	if _, err := LoadDir("s", filepath.Join(dir, "none")); err == nil {
		t.Fatal("want missing dir error")
	}
	out := t.TempDir()
	must(t, os.WriteFile(filepath.Join(out, "secret"), []byte("x"), 0o644))
	d2 := t.TempDir()
	must(t, os.WriteFile(filepath.Join(d2, "SKILL.md"), []byte("---\ndescription: d\n---\n"), 0o644))
	must(t, os.Symlink(filepath.Join(out, "secret"), filepath.Join(d2, "link")))
	if _, err := LoadDir("s", d2); err == nil {
		t.Fatal("want error for symlink")
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
