package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

const testSkillMD = "---\nname: lint\ndescription: Run the linter\n---\nBody\n"

func TestSkillPoolConfig(t *testing.T) {
	for _, file := range []string{"orc.yaml", "worker.yaml"} {
		head := "id: e\n"
		if file == "orc.yaml" {
			head = "workflows_dir: wf\n"
		}
		load := func(t *testing.T, dir, body string) error {
			t.Helper()
			path := filepath.Join(dir, file)
			require.NoError(t, os.WriteFile(path, []byte(head+body), 0o600))
			var err error
			if file == "orc.yaml" {
				_, err = loadCPConfig(path)
			} else {
				_, err = loadWorkerConfig(path)
			}
			return err
		}
		t.Run(file+" valid", func(t *testing.T) {
			dir := t.TempDir()
			writeSkillFiles(t, dir, map[string]string{"skills/lint/SKILL.md": testSkillMD})
			require.NoError(t, load(t, dir, "skill_pool:\n  lint: skills/lint\nskills: [lint]\n"))
		})
		t.Run(file+" missing directory", func(t *testing.T) {
			require.ErrorContains(t, load(t, t.TempDir(), "skill_pool:\n  lint: nope\n"), "skill_pool lint")
		})
		t.Run(file+" malformed skill", func(t *testing.T) {
			dir := t.TempDir()
			writeSkillFiles(t, dir, map[string]string{"s/SKILL.md": "no frontmatter"})
			require.ErrorContains(t, load(t, dir, "skill_pool:\n  lint: s\n"), "skill_pool lint")
		})
		t.Run(file+" bad pool name", func(t *testing.T) {
			dir := t.TempDir()
			writeSkillFiles(t, dir, map[string]string{"s/SKILL.md": testSkillMD})
			require.ErrorContains(t, load(t, dir, "skill_pool:\n  Bad_Name: s\n"), "invalid skill name")
		})
		t.Run(file+" bad selection", func(t *testing.T) {
			require.ErrorContains(t, load(t, t.TempDir(), "skills: [\"No Good\"]\n"), "skills: invalid skill name")
		})
		t.Run(file+" unknown key", func(t *testing.T) {
			require.Error(t, load(t, t.TempDir(), "skill_poool: {}\n"))
		})
	}
}

func writeSkillFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for p, c := range files {
		full := filepath.Join(dir, p)
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
		require.NoError(t, os.WriteFile(full, []byte(c), 0o644))
	}
}
