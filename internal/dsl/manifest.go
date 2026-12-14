package dsl

import (
	"fmt"

	"github.com/goccy/go-yaml"

	"orc/internal/core"
)

type manifestFile struct {
	Description string            `yaml:"description"`
	Base        string            `yaml:"base"`
	Merge       string            `yaml:"merge"`
	Rules       string            `yaml:"rules"`
	Setup       []string          `yaml:"setup"`
	Validate    []string          `yaml:"validate"`
	Interfaces  []string          `yaml:"interfaces"`
	SkillPool   map[string]string `yaml:"skill_pool"`
	Skills      []string          `yaml:"skills"`
	Worker      any               `yaml:"worker"`
}

// ParseManifest parses .orc/repo.yaml. Unknown keys are errors. Absent
// fields stay empty: their defaults (base: the default branch) come from
// the repository, filled by the readers.
func ParseManifest(src []byte) (core.RepoManifest, error) {
	var m manifestFile
	if err := yaml.UnmarshalWithOptions(src, &m, yaml.DisallowUnknownField()); err != nil {
		return core.RepoManifest{}, fmt.Errorf("manifest: %s", yaml.FormatError(err, false, false))
	}
	for name := range m.SkillPool {
		if !core.ValidSkillName(name) {
			return core.RepoManifest{}, fmt.Errorf("manifest: skill_pool: invalid skill name %q", name)
		}
	}
	for _, name := range m.Skills {
		if !core.ValidSkillName(name) {
			return core.RepoManifest{}, fmt.Errorf("manifest: skills: invalid skill name %q", name)
		}
	}
	return core.RepoManifest{
		SkillPool: m.SkillPool, Skills: m.Skills,
		Description: m.Description, Base: m.Base, Merge: m.Merge, Rules: m.Rules,
		Setup: m.Setup, Validate: m.Validate, Interfaces: m.Interfaces,
	}, nil
}
