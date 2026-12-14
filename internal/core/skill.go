package core

import (
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

// A skill is a directory with a SKILL.md and text files beside it. The pure
// parts (name, checks, limits, pool) live here; internal/skill reads the disk.

const (
	// SkillFile is the file every skill has.
	SkillFile = "SKILL.md"
	// MaxSkillNameLen is the longest skill name.
	MaxSkillNameLen = 64
	// MaxSkillBytes is the limit of the total size of the files of a skill.
	MaxSkillBytes = 1 << 20
)

var skillNameRe = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// Skill is a named set of text files (path to content), SKILL.md included.
type Skill struct {
	Name  string            `json:"name"`
	Files map[string]string `json:"files"`
}

// SkillLayout says where an agent loads project skills from, relative to its
// working directory.
type SkillLayout struct {
	// WriteDir is where copies of skills are written.
	WriteDir string
	// ReadDirs are the directories the agent reads skills from.
	ReadDirs []string
}

// ValidSkillName reports whether name is a valid skill name.
func ValidSkillName(name string) bool {
	return len(name) <= MaxSkillNameLen && skillNameRe.MatchString(name)
}

// CheckSkill checks the files of the skill name. strict also requires a
// non-empty description in the frontmatter of SKILL.md.
func CheckSkill(name string, files map[string]string, strict bool) error {
	if !ValidSkillName(name) {
		return fmt.Errorf("skill %q: invalid name (lowercase letters, digits and single hyphens, at most %d characters)", name, MaxSkillNameLen)
	}
	main, ok := files[SkillFile]
	if !ok {
		return fmt.Errorf("skill %q: no %s", name, SkillFile)
	}
	total := 0
	for p, content := range files {
		if p == "" || path.IsAbs(p) || path.Clean(p) != p || p == ".." || strings.HasPrefix(p, "../") {
			return fmt.Errorf("skill %q: invalid file path %q", name, p)
		}
		if strings.ContainsRune(content, 0) || !utf8.ValidString(content) {
			return fmt.Errorf("skill %q: file %q is binary", name, p)
		}
		total += len(content)
	}
	if total > MaxSkillBytes {
		return fmt.Errorf("skill %q: %d bytes in total, the limit is %d", name, total, MaxSkillBytes)
	}
	fm := skillFrontmatter(main)
	if n, has := fm["name"]; has && n != name {
		return fmt.Errorf("skill %q: name %q in %s does not match", name, n, SkillFile)
	}
	if strict && fm["description"] == "" {
		return fmt.Errorf("skill %q: %s needs a description in its frontmatter", name, SkillFile)
	}
	return nil
}

// skillFrontmatter reads the top-level "key: value" lines of the frontmatter.
func skillFrontmatter(content string) map[string]string {
	out := map[string]string{}
	content = strings.TrimPrefix(content, "\ufeff")
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return out
	}
	for _, l := range lines[1:] {
		if strings.TrimSpace(l) == "---" {
			break
		}
		if l == "" || l[0] == ' ' || l[0] == '\t' || l[0] == '#' {
			continue
		}
		k, v, ok := strings.Cut(l, ":")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
			v = v[1 : len(v)-1]
		}
		out[strings.TrimSpace(k)] = v
	}
	return out
}

// SkillPool holds skills by name. The same name with identical files counts
// once; with different files it is an error.
type SkillPool struct {
	skills map[string]Skill
}

// NewSkillPool returns an empty pool.
func NewSkillPool() *SkillPool { return &SkillPool{skills: map[string]Skill{}} }

// Add adds s, or errors when the name is in the pool with different files.
func (p *SkillPool) Add(s Skill) error {
	if p.skills == nil {
		p.skills = map[string]Skill{}
	}
	old, ok := p.skills[s.Name]
	if !ok {
		p.skills[s.Name] = s
		return nil
	}
	if len(old.Files) != len(s.Files) {
		return fmt.Errorf("skill %q is defined twice with different files", s.Name)
	}
	for k, v := range s.Files {
		if ov, ok := old.Files[k]; !ok || ov != v {
			return fmt.Errorf("skill %q is defined twice with different files", s.Name)
		}
	}
	return nil
}

// Get returns the skill name.
func (p *SkillPool) Get(name string) (Skill, bool) {
	s, ok := p.skills[name]
	return s, ok
}

// Names returns the names in the pool, sorted.
func (p *SkillPool) Names() []string {
	names := make([]string, 0, len(p.skills))
	for n := range p.skills {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}
