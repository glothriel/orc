package core

import (
	"strings"
	"testing"
)

func TestCheckSkill(t *testing.T) {
	good := "---\nname: a-b\ndescription: Does a thing\n---\nbody\n"
	cases := []struct {
		name   string
		skill  string
		files  map[string]string
		strict bool
		want   string
	}{
		{"ok", "a-b", map[string]string{"SKILL.md": good}, true, ""},
		{"bad name", "A_b", map[string]string{"SKILL.md": good}, true, "invalid name"},
		{"long name", strings.Repeat("a", 65), map[string]string{"SKILL.md": good}, true, "invalid name"},
		{"no skill md", "a-b", map[string]string{"x.md": "x"}, false, "no SKILL.md"},
		{"mismatch", "a-c", map[string]string{"SKILL.md": good}, false, "does not match"},
		{"binary", "a-b", map[string]string{"SKILL.md": good, "b": "a\x00b"}, false, "binary"},
		{"too big", "a-b", map[string]string{"SKILL.md": good, "b": strings.Repeat("x", MaxSkillBytes)}, false, "limit"},
		{"escaping path", "a-b", map[string]string{"SKILL.md": good, "../b": "x"}, false, "invalid file path"},
		{"no description strict", "a-b", map[string]string{"SKILL.md": "---\nname: a-b\n---\n"}, true, "description"},
		{"no frontmatter strict", "a-b", map[string]string{"SKILL.md": "hi"}, true, "description"},
		{"no description lenient", "a-b", map[string]string{"SKILL.md": "hi"}, false, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := CheckSkill(c.skill, c.files, c.strict)
			if c.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want %q", err, c.want)
			}
		})
	}
}

func TestSkillPool(t *testing.T) {
	p := NewSkillPool()
	a := Skill{Name: "x", Files: map[string]string{"SKILL.md": "1"}}
	if err := p.Add(a); err != nil {
		t.Fatal(err)
	}
	if err := p.Add(Skill{Name: "x", Files: map[string]string{"SKILL.md": "1"}}); err != nil {
		t.Fatal(err)
	}
	if err := p.Add(Skill{Name: "x", Files: map[string]string{"SKILL.md": "2"}}); err == nil {
		t.Fatal("want collision")
	}
	if err := p.Add(Skill{Name: "x", Files: map[string]string{"SKILL.md": "1", "b": ""}}); err == nil {
		t.Fatal("want collision")
	}
	_ = p.Add(Skill{Name: "a", Files: map[string]string{"SKILL.md": "1"}})
	if got := strings.Join(p.Names(), ","); got != "a,x" {
		t.Fatal(got)
	}
	if _, ok := p.Get("x"); !ok {
		t.Fatal("missing")
	}
}
