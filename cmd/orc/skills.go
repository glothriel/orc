package main

import (
	"fmt"
	"slices"
	"sort"

	"orc/internal/core"
	"orc/internal/plugin"
)

// skillCatalog is the control plane's skill pool: the skills of orc.yaml and
// of plugins, and the selection of orc.yaml (core.SkillCatalog).
type skillCatalog struct {
	pool     *core.SkillPool
	selected []string
}

var _ core.SkillCatalog = (*skillCatalog)(nil)

// newSkillCatalog builds the pool from the skills of orc.yaml and the
// contributions of plugins, in name order. A name defined twice with
// different files is an error.
func newSkillCatalog(own map[string]core.Skill, selected []string, plugins map[string]plugin.Contribution) (*skillCatalog, error) {
	pool := core.NewSkillPool()
	for _, name := range sortedKeys(own) {
		if err := pool.Add(own[name]); err != nil {
			return nil, fmt.Errorf("skill_pool: %w", err)
		}
	}
	for _, p := range sortedKeys(plugins) {
		c := plugins[p]
		for _, name := range sortedKeys(c.Skills) {
			sk := c.Skills[name]
			sk.Name = name
			if err := pool.Add(sk); err != nil {
				return nil, fmt.Errorf("plugins.%s: %w", p, err)
			}
		}
	}
	return &skillCatalog{pool: pool, selected: slices.Clone(selected)}, nil
}

// Select implements core.SkillCatalog.
func (c *skillCatalog) Select(requested []string) ([]string, []core.Skill) {
	set := map[string]bool{}
	for _, n := range c.selected {
		set[n] = true
	}
	for _, n := range requested {
		set[n] = true
	}
	names := make([]string, 0, len(set))
	for n := range set {
		names = append(names, n)
	}
	sort.Strings(names)
	var skills []core.Skill
	for _, n := range names {
		if s, ok := c.pool.Get(n); ok {
			skills = append(skills, s)
		}
	}
	return names, skills
}

// checkSkillCollisions builds the catalog of a loaded config from the offline
// contributions of its configured plugins, to reject a collision early.
func checkSkillCollisions(c cpConfig) error {
	reg := newPluginRegistry(c.script)
	offline := map[string]plugin.Contribution{}
	for _, name := range reg.Names() {
		node, ok := c.Plugins[name]
		if !ok {
			continue
		}
		p, _ := reg.Get(name)
		offline[name] = p.Offline(nodeDecoder(name, node))
	}
	_, err := newSkillCatalog(c.skills, c.Skills, offline)
	return err
}
