package skills

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"orc/internal/core"
)

type localExec struct{}

func (localExec) Run(ctx context.Context, spec core.ExecSpec) (core.ExecResult, error) {
	cmd := exec.CommandContext(ctx, spec.Command, spec.Args...)
	cmd.Dir = spec.Dir
	var o, e strings.Builder
	cmd.Stdout, cmd.Stderr = &o, &e
	err := cmd.Run()
	res := core.ExecResult{Stdout: o.String(), Stderr: e.String()}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		res.ExitCode = ee.ExitCode()
		return res, nil
	}
	return res, err
}

func put(t *testing.T, p, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

const skillMD = "---\nname: x\ndescription: d\nallowed-tools: Bash\n---\nbody\n"

var claude = core.SkillLayout{WriteDir: ".claude/skills", ReadDirs: []string{".claude/skills"}}                                           //nolint:gochecknoglobals // test layouts
var opencode = core.SkillLayout{WriteDir: ".opencode/skills", ReadDirs: []string{".opencode/skills", ".claude/skills", ".agents/skills"}} //nolint:gochecknoglobals // test layouts

// repo makes a git clone with one branch-carrying repository.
func repo(t *testing.T) (string, core.WorkspaceDir) {
	t.Helper()
	dir := t.TempDir()
	if out, err := exec.Command("git", "-C", dir, "init", "-q").CombinedOutput(); err != nil {
		t.Fatal(string(out), err)
	}
	return dir, core.WorkspaceDir{Root: dir, Path: dir, Repos: []core.RepoDir{{Repo: "o/r", Branch: "b", Path: dir}}}
}

func in(dir string, ws core.WorkspaceDir, l core.SkillLayout, names ...string) Input {
	return Input{Layout: l, Dir: dir, Workspace: ws, JobID: "job1", JobNames: names}
}

func TestNativeSkillUntouched(t *testing.T) {
	dir, ws := repo(t)
	put(t, filepath.Join(dir, ".claude/skills/x/SKILL.md"), skillMD)
	plan, err := Resolve(context.Background(), localExec{}, in(dir, ws, claude, "x"))
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Copies) != 0 || len(plan.Names) != 1 {
		t.Fatalf("plan %+v", plan)
	}
}

func TestOpencodeSkillToClaudeAndBack(t *testing.T) {
	dir, ws := repo(t)
	put(t, filepath.Join(dir, ".opencode/skills/x/SKILL.md"), skillMD)
	put(t, filepath.Join(dir, ".opencode/skills/x/ref/a.txt"), "a")
	ctx := context.Background()
	plan, err := Resolve(ctx, localExec{}, in(dir, ws, claude, "x"))
	if err != nil || len(plan.Copies) != 1 {
		t.Fatalf("%v %+v", err, plan)
	}
	cleanup, err := plan.Apply(ctx, localExec{})
	if err != nil {
		t.Fatal(err)
	}
	if read(t, filepath.Join(dir, ".claude/skills/x/SKILL.md")) != skillMD || read(t, filepath.Join(dir, ".claude/skills/x/ref/a.txt")) != "a" {
		t.Fatal("copy differs")
	}
	if read(t, filepath.Join(dir, ".opencode/skills/x/SKILL.md")) != skillMD {
		t.Fatal("source changed")
	}
	if read(t, filepath.Join(dir, ".git/info/exclude")) == "" || !strings.Contains(read(t, filepath.Join(dir, ".git/info/exclude")), "/.claude/skills/x/\n") {
		t.Fatal("no exclude line")
	}
	if err := cleanup(ctx); err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Join(dir, ".claude/skills/x")) || strings.Contains(read(t, filepath.Join(dir, ".git/info/exclude")), "x/") {
		t.Fatal("not cleaned")
	}
	if !exists(filepath.Join(dir, ".opencode/skills/x/SKILL.md")) {
		t.Fatal("source removed")
	}

	// the reverse: a claude skill is native for opencode
	dir2, ws2 := repo(t)
	put(t, filepath.Join(dir2, ".claude/skills/x/SKILL.md"), skillMD)
	plan, err = Resolve(ctx, localExec{}, in(dir2, ws2, opencode, "x"))
	if err != nil || len(plan.Copies) != 0 {
		t.Fatalf("%v %+v", err, plan)
	}
	// and an opencode skill for opencode is native
	dir3, ws3 := repo(t)
	put(t, filepath.Join(dir3, ".opencode/skills/x/SKILL.md"), skillMD)
	plan, _ = Resolve(ctx, localExec{}, in(dir3, ws3, opencode, "x"))
	if len(plan.Copies) != 0 {
		t.Fatalf("%+v", plan)
	}
}

func TestExcludeLinesKeptWhenPresent(t *testing.T) {
	dir, ws := repo(t)
	ctx := context.Background()
	put(t, filepath.Join(dir, ".opencode/skills/x/SKILL.md"), skillMD)
	ex := filepath.Join(dir, ".git/info/exclude")
	put(t, ex, "foo\n/.claude/skills/x/")
	plan, _ := Resolve(ctx, localExec{}, in(dir, ws, claude, "x"))
	cleanup, err := plan.Apply(ctx, localExec{})
	if err != nil {
		t.Fatal(err)
	}
	if got := read(t, ex); got != "foo\n/.claude/skills/x/" {
		t.Fatalf("exclude changed: %q", got)
	}
	_ = cleanup(ctx)
	if got := read(t, ex); got != "foo\n/.claude/skills/x/" {
		t.Fatalf("exclude changed: %q", got)
	}
}

func TestCollisionAndUnknown(t *testing.T) {
	dir, ws := repo(t)
	ctx := context.Background()
	put(t, filepath.Join(dir, ".claude/skills/x/SKILL.md"), skillMD)
	put(t, filepath.Join(dir, ".opencode/skills/x/SKILL.md"), skillMD+"more")
	if _, err := Resolve(ctx, localExec{}, in(dir, ws, claude, "x")); err == nil || !strings.Contains(err.Error(), "differ") {
		t.Fatalf("err %v", err)
	}
	if _, err := Resolve(ctx, localExec{}, in(dir, ws, claude, "nope")); err == nil || !strings.Contains(err.Error(), "no source has it") {
		t.Fatalf("err %v", err)
	}
	// identical files in two sources count once
	dir, ws = repo(t)
	put(t, filepath.Join(dir, ".claude/skills/x/SKILL.md"), skillMD)
	put(t, filepath.Join(dir, ".opencode/skills/x/SKILL.md"), skillMD)
	i := in(dir, ws, claude, "x")
	i.WorkerPool = map[string]core.Skill{"x": {Files: map[string]string{"SKILL.md": skillMD}}}
	plan, err := Resolve(ctx, localExec{}, i)
	if err != nil || len(plan.Copies) != 0 {
		t.Fatalf("%v %+v", err, plan)
	}
	// an unmarked target with other files is a collision
	dir, ws = repo(t)
	put(t, filepath.Join(dir, ".claude/skills/x/SKILL.md"), "mine")
	i = in(dir, ws, claude, "x")
	i.JobSkills = []core.Skill{{Name: "x", Files: map[string]string{"SKILL.md": skillMD}}}
	if _, err := Resolve(ctx, localExec{}, i); err == nil {
		t.Fatal("want collision")
	}
}

func TestDiscoveredChecks(t *testing.T) {
	dir, ws := repo(t)
	ctx := context.Background()
	put(t, filepath.Join(dir, ".claude/skills/x/SKILL.md"), "no frontmatter at all")
	if _, err := Resolve(ctx, localExec{}, in(dir, ws, claude, "x")); err != nil {
		t.Fatalf("no description must load: %v", err)
	}
	put(t, filepath.Join(dir, ".claude/skills/y/SKILL.md"), skillMD)
	put(t, filepath.Join(dir, ".claude/skills/y/bin.dat"), "a\x00b")
	if _, err := Resolve(ctx, localExec{}, in(dir, ws, claude, "y")); err == nil || !strings.Contains(err.Error(), "binary") {
		t.Fatalf("err %v", err)
	}
	// an unselected malformed skill does not matter
	if _, err := Resolve(ctx, localExec{}, in(dir, ws, claude, "x")); err != nil {
		t.Fatal(err)
	}
}

func TestRepoPool(t *testing.T) {
	dir, ws := repo(t)
	ctx := context.Background()
	put(t, filepath.Join(dir, "docs/skills/p/SKILL.md"), "---\ndescription: d\n---\n")
	ws.Repos[0].Manifest = core.RepoManifest{SkillPool: map[string]string{"p": "../docs/skills/p"}, Skills: []string{"p"}}
	plan, err := Resolve(ctx, localExec{}, in(dir, ws, claude))
	if err != nil || len(plan.Copies) != 1 {
		t.Fatalf("%v %+v", err, plan)
	}
	put(t, filepath.Join(dir, "docs/skills/q/SKILL.md"), "no description")
	ws.Repos[0].Manifest = core.RepoManifest{SkillPool: map[string]string{"q": "../docs/skills/q"}, Skills: []string{"q"}}
	if _, err := Resolve(ctx, localExec{}, in(dir, ws, claude)); err == nil || !strings.Contains(err.Error(), "description") {
		t.Fatalf("err %v", err)
	}
	ws.Repos[0].Manifest = core.RepoManifest{SkillPool: map[string]string{"q": "../../outside"}, Skills: []string{"q"}}
	if _, err := Resolve(ctx, localExec{}, in(dir, ws, claude)); err == nil || !strings.Contains(err.Error(), "leaves the repository") {
		t.Fatalf("err %v", err)
	}
}

func TestStaleMarker(t *testing.T) {
	dir, ws := repo(t)
	ctx := context.Background()
	put(t, filepath.Join(dir, ".claude/skills/x/SKILL.md"), "old")
	put(t, filepath.Join(dir, ".claude/skills/x/gone.txt"), "old")
	put(t, filepath.Join(dir, ".claude/skills/x/"+MarkerFile), "dead-job")
	i := in(dir, ws, claude, "x")
	i.JobSkills = []core.Skill{{Name: "x", Files: map[string]string{"SKILL.md": skillMD}}}
	plan, err := Resolve(ctx, localExec{}, i)
	if err != nil || len(plan.Copies) != 1 || !plan.Copies[0].Replace {
		t.Fatalf("%v %+v", err, plan)
	}
	cleanup, err := plan.Apply(ctx, localExec{})
	if err != nil {
		t.Fatal(err)
	}
	if read(t, filepath.Join(dir, ".claude/skills/x/SKILL.md")) != skillMD || exists(filepath.Join(dir, ".claude/skills/x/gone.txt")) {
		t.Fatal("not replaced")
	}
	if read(t, filepath.Join(dir, ".claude/skills/x/"+MarkerFile)) != "job1" {
		t.Fatal("marker")
	}
	_ = cleanup(ctx)
	if exists(filepath.Join(dir, ".claude/skills/x")) {
		t.Fatal("not removed")
	}
}

func TestMultiRepositoryWorkspace(t *testing.T) {
	root := t.TempDir()
	a, b := filepath.Join(root, "o__a"), filepath.Join(root, "o__base")
	put(t, filepath.Join(a, ".claude/skills/x/SKILL.md"), skillMD)
	put(t, filepath.Join(b, ".claude/skills/z/SKILL.md"), skillMD)
	ws := core.WorkspaceDir{Root: root, Path: root, Repos: []core.RepoDir{
		{Repo: "o/a", Branch: "br", Path: a},
		{Repo: "o/base", Path: b, ReadOnly: true, Manifest: core.RepoManifest{Skills: []string{"w"}}},
	}}
	ctx := context.Background()
	plan, err := Resolve(ctx, localExec{}, in(root, ws, claude, "x"))
	if err != nil || len(plan.Copies) != 1 || plan.Copies[0].Target != filepath.Join(root, ".claude/skills/x") {
		t.Fatalf("%v %+v", err, plan)
	}
	// the branch-less repository neither selects nor provides
	if len(plan.Names) != 1 {
		t.Fatalf("names %v", plan.Names)
	}
	if _, err := Resolve(ctx, localExec{}, in(root, ws, claude, "z")); err == nil {
		t.Fatal("z of a base checkout must be unknown")
	}
	cleanup, err := plan.Apply(ctx, localExec{})
	if err != nil {
		t.Fatal(err)
	}
	if !exists(filepath.Join(root, ".claude/skills/x/SKILL.md")) {
		t.Fatal("no copy")
	}
	_ = cleanup(ctx)
	if exists(filepath.Join(root, ".claude/skills/x")) {
		t.Fatal("not removed")
	}
}

func TestNothingSelected(t *testing.T) {
	plan, err := Resolve(context.Background(), localExec{}, Input{})
	if err != nil || len(plan.Names) != 0 {
		t.Fatal(err, plan)
	}
	cleanup, err := plan.Apply(context.Background(), localExec{})
	if err != nil || cleanup(context.Background()) != nil {
		t.Fatal(err)
	}
}
