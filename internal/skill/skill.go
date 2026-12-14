// Package skill reads skills from disk. Only cmd/ imports it.
package skill

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"orc/internal/core"
)

// LoadDir reads the skill directory dir as the skill name and checks it in
// strict mode. Paths that leave dir (symlinks out of it) are rejected.
func LoadDir(name, dir string) (core.Skill, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return core.Skill{}, fmt.Errorf("skill %q: %w", name, err)
	}
	defer func() { _ = root.Close() }()
	files := map[string]string{}
	total := 0
	err = fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("%q is not a regular file", p)
		}
		b, err := fs.ReadFile(root.FS(), filepath.ToSlash(p))
		if err != nil {
			return fmt.Errorf("read %q: %w", p, err)
		}
		if total += len(b); total > core.MaxSkillBytes {
			return fmt.Errorf("more than %d bytes in total", core.MaxSkillBytes)
		}
		files[p] = string(b)
		return nil
	})
	if err != nil {
		return core.Skill{}, fmt.Errorf("skill %q: %w", name, err)
	}
	if err := core.CheckSkill(name, files, true); err != nil {
		return core.Skill{}, err
	}
	return core.Skill{Name: name, Files: files}, nil
}
