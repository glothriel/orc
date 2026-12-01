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

// DefaultBase is the base branch of a manifest without base.
const DefaultBase = "main"

// ParseManifest parses .orc/repo.yaml. Unknown keys are errors.
func ParseManifest(src []byte) (core.RepoManifest, error) {
	var m manifestFile
	if err := yaml.UnmarshalWithOptions(src, &m, yaml.DisallowUnknownField()); err != nil {
		return core.RepoManifest{}, fmt.Errorf("manifest: %s", yaml.FormatError(err, false, false))
	}
	if m.Base == "" {
		m.Base = DefaultBase
	}
	return core.RepoManifest{
		Description: m.Description, Base: m.Base, Merge: m.Merge, Rules: m.Rules,
		Setup: m.Setup, Validate: m.Validate, Interfaces: m.Interfaces,
	}, nil
}
