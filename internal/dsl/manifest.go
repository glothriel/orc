package dsl

import (
	"fmt"

	"github.com/goccy/go-yaml"

	"orc/internal/core"
)

type manifestFile struct {
	Description string   `yaml:"description"`
	Base        string   `yaml:"base"`
	Merge       string   `yaml:"merge"`
	Rules       string   `yaml:"rules"`
	Setup       []string `yaml:"setup"`
	Validate    []string `yaml:"validate"`
	Interfaces  []string `yaml:"interfaces"`
	Edge        any      `yaml:"edge"`
}

// ParseManifest parses .orc/repo.yaml. Unknown keys are errors. Absent
// fields stay empty: their defaults (base: the default branch) come from
// the repository, filled by the readers.
func ParseManifest(src []byte) (core.RepoManifest, error) {
	var m manifestFile
	if err := yaml.UnmarshalWithOptions(src, &m, yaml.DisallowUnknownField()); err != nil {
		return core.RepoManifest{}, fmt.Errorf("manifest: %s", yaml.FormatError(err, false, false))
	}
	return core.RepoManifest{
		Description: m.Description, Base: m.Base, Merge: m.Merge, Rules: m.Rules,
		Setup: m.Setup, Validate: m.Validate, Interfaces: m.Interfaces,
	}, nil
}
