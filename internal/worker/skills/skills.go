// Package skills resolves the skills selected for an agent and puts them in
// place in the agent's working directory (R4, R6, R7, R10 of #516).
package skills

import (
	"context"
	"fmt"
	"path"
	"sort"
	"strings"

	"orc/internal/core"
)

// MarkerFile is written in every copy and holds the ID of the job that made it.
const MarkerFile = ".orc-skill-job"

// discoveryDirs are the directories of a repository whose skills join the pool.
func discoveryDirs() []string { return []string{".claude/skills", ".opencode/skills"} }

// Input is what Resolve needs.
type Input struct {
	Layout core.SkillLayout
	// Dir is the working directory of the agent (WorkspaceDir.Path).
	Dir       string
	Workspace core.WorkspaceDir
	// JobID names the copies' marker.
	JobID string
	// JobNames and JobSkills are the selection and the skills of the control
	// plane layers, carried by the job.
	JobNames  []string
	JobSkills []core.Skill
	// WorkerPool and WorkerNames are the pool and the selection of worker.yaml.
	WorkerPool  map[string]core.Skill
	WorkerNames []string
}

// Copy is one skill to copy into the write directory.
type Copy struct {
	Skill core.Skill
	// Target is the directory of the copy.
	Target string
	// Replace is set when a stale copy of another job sits at Target.
	Replace bool
}

// Plan is the outcome of Resolve.
type Plan struct {
	// Names are the effective skills, sorted.
	Names []string
	// Copies are the skills not already loadable by the agent.
	Copies []Copy

	dir      string
	writeDir string
	jobID    string
	// exclude says whether Apply keeps the copies out of the clone's git.
	exclude bool
}

type candidate struct {
	skill  core.Skill
	origin string
	// dir is the directory the skill was read from, for repository skills.
	dir string
}

// Resolve unites the selections of all layers, finds each selected skill in
// every source and decides which ones need a copy. It reads through exec and
// changes nothing.
func Resolve(ctx context.Context, exec core.Exec, in Input) (Plan, error) {
	sel := map[string]bool{}
	for _, n := range in.JobNames {
		sel[n] = true
	}
	for _, n := range in.WorkerNames {
		sel[n] = true
	}
	var repos []core.RepoDir
	for _, r := range in.Workspace.Repos {
		if r.Branch == "" {
			continue // a read-only base checkout is context only
		}
		repos = append(repos, r)
		for _, n := range r.Manifest.Skills {
			sel[n] = true
		}
	}
	plan := Plan{dir: in.Dir, writeDir: in.Layout.WriteDir, jobID: in.JobID}
	for n := range sel {
		plan.Names = append(plan.Names, n)
	}
	sort.Strings(plan.Names)
	if len(plan.Names) == 0 {
		return plan, nil
	}
	if in.Layout.WriteDir == "" {
		return Plan{}, fmt.Errorf("skills %s are selected but the agent has no skill directory", strings.Join(plan.Names, ", "))
	}

	cands := map[string][]candidate{}
	for _, s := range in.JobSkills {
		if sel[s.Name] {
			cands[s.Name] = append(cands[s.Name], candidate{skill: s, origin: "the control plane"})
		}
	}
	for n, s := range in.WorkerPool {
		if sel[n] {
			s.Name = n
			cands[n] = append(cands[n], candidate{skill: s, origin: "worker.yaml"})
		}
	}
	for _, r := range repos {
		for _, d := range discoveryDirs() {
			root := path.Join(r.Path, d)
			names, err := listDirs(ctx, exec, root)
			if err != nil {
				return Plan{}, err
			}
			for _, n := range names {
				if !sel[n] {
					continue
				}
				dir := path.Join(root, n)
				files, err := readTree(ctx, exec, dir)
				if err != nil {
					return Plan{}, err
				}
				if _, ok := files[core.SkillFile]; !ok {
					continue // a directory without SKILL.md is no skill
				}
				if _, ok := files[MarkerFile]; ok {
					continue // a copy of a job, not a skill of the repository
				}
				if err := core.CheckSkill(n, files, false); err != nil {
					return Plan{}, fmt.Errorf("%s/%s: %w", r.Repo, d, err)
				}
				cands[n] = append(cands[n], candidate{skill: core.Skill{Name: n, Files: files}, origin: r.Repo + "/" + d, dir: dir})
			}
		}
		repoRoot := path.Clean(r.Path)
		for n, p := range r.Manifest.SkillPool {
			if !sel[n] {
				continue
			}
			dir := path.Join(r.Path, ".orc", p)
			if dir != repoRoot && !strings.HasPrefix(dir, repoRoot+"/") {
				return Plan{}, fmt.Errorf("skill %q: path %q of %s leaves the repository", n, p, r.Repo)
			}
			files, err := readTree(ctx, exec, dir)
			if err != nil {
				return Plan{}, err
			}
			if err := core.CheckSkill(n, files, true); err != nil {
				return Plan{}, fmt.Errorf("%s skill_pool: %w", r.Repo, err)
			}
			cands[n] = append(cands[n], candidate{skill: core.Skill{Name: n, Files: files}, origin: r.Repo + " skill_pool", dir: dir})
		}
	}

	native := map[string]bool{}
	for _, rd := range in.Layout.ReadDirs {
		native[path.Join(in.Dir, rd)] = true
	}
	for _, n := range plan.Names {
		cs := cands[n]
		if len(cs) == 0 {
			return Plan{}, fmt.Errorf("skill %q is selected but no source has it", n)
		}
		pool := core.NewSkillPool()
		for _, c := range cs {
			if err := pool.Add(c.skill); err != nil {
				return Plan{}, fmt.Errorf("skill %q: sources differ (%s): %w", n, origins(cs), err)
			}
		}
		sk, _ := pool.Get(n)
		isNative := false
		for _, c := range cs {
			if c.dir != "" && native[path.Dir(c.dir)] {
				isNative = true
			}
		}
		if isNative {
			continue
		}
		target := path.Join(in.Dir, in.Layout.WriteDir, n)
		existing, err := readTree(ctx, exec, target)
		if err != nil {
			return Plan{}, err
		}
		cp := Copy{Skill: sk, Target: target}
		if _, marked := existing[MarkerFile]; marked {
			cp.Replace = true
		} else if len(existing) > 0 {
			if !sameFiles(existing, sk.Files) {
				return Plan{}, fmt.Errorf("skill %q: %s is a skill of the repository with other files than the selected one", n, target)
			}
			continue // the repository has the very skill there
		}
		plan.Copies = append(plan.Copies, cp)
	}
	for _, r := range in.Workspace.Repos {
		if r.Branch != "" && path.Clean(r.Path) == path.Clean(in.Dir) {
			plan.exclude = true
		}
	}
	return plan, nil
}

// Apply writes the copies and, in a worktree, keeps them out of git. The
// returned cleanup removes the copies and exactly the exclude lines Apply
// added; it is safe to call after an error of Apply too (Apply calls it).
func (p Plan) Apply(ctx context.Context, exec core.Exec) (cleanup func(context.Context) error, err error) {
	var written []string
	var excludePath string
	var added []string
	cleanup = func(ctx context.Context) error {
		var errs []string
		for _, t := range written {
			if err := rm(ctx, exec, t); err != nil {
				errs = append(errs, err.Error())
			}
		}
		if len(added) > 0 {
			if err := removeLines(ctx, exec, excludePath, added); err != nil {
				errs = append(errs, err.Error())
			}
		}
		written, added = nil, nil
		if len(errs) > 0 {
			return fmt.Errorf("skills cleanup: %s", strings.Join(errs, "; "))
		}
		return nil
	}
	if len(p.Copies) == 0 {
		return cleanup, nil
	}
	fail := func(err error) (func(context.Context) error, error) {
		_ = cleanup(context.WithoutCancel(ctx))
		return func(context.Context) error { return nil }, err
	}
	if p.exclude {
		excludePath, err = excludeFile(ctx, exec, p.dir)
		if err != nil {
			return fail(err)
		}
		content, _, err := core.ReadFile(ctx, exec, excludePath)
		if err != nil {
			return fail(err)
		}
		have := map[string]bool{}
		for _, l := range strings.Split(content, "\n") {
			have[l] = true
		}
		var add strings.Builder
		if content != "" && !strings.HasSuffix(content, "\n") {
			add.WriteString("\n")
		}
		for _, c := range p.Copies {
			line := "/" + path.Join(p.writeDir, c.Skill.Name) + "/"
			if have[line] {
				continue
			}
			have[line] = true
			added = append(added, line)
			add.WriteString(line + "\n")
		}
		if len(added) > 0 {
			if err := core.WriteFile(ctx, exec, excludePath, add.String(), true); err != nil {
				added = nil
				return fail(err)
			}
		}
	}
	for _, c := range p.Copies {
		if c.Replace {
			if err := rm(ctx, exec, c.Target); err != nil {
				return fail(err)
			}
		}
		written = append(written, c.Target)
		for f, content := range c.Skill.Files {
			if err := core.WriteFile(ctx, exec, path.Join(c.Target, f), content, false); err != nil {
				return fail(err)
			}
		}
		if err := core.WriteFile(ctx, exec, path.Join(c.Target, MarkerFile), p.jobID, false); err != nil {
			return fail(err)
		}
	}
	return cleanup, nil
}

func origins(cs []candidate) string {
	var o []string
	for _, c := range cs {
		o = append(o, c.origin)
	}
	return strings.Join(o, ", ")
}

func sameFiles(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}
	return true
}

// listDirs returns the names of the directories directly in dir; a missing
// dir has none.
func listDirs(ctx context.Context, exec core.Exec, dir string) ([]string, error) {
	out, err := find(ctx, exec, dir, "-mindepth", "1", "-maxdepth", "1", "-type", "d")
	if err != nil {
		return nil, err
	}
	var names []string
	for _, l := range out {
		names = append(names, path.Base(l))
	}
	return names, nil
}

// readTree reads every regular file under dir (path relative to dir to
// content), the marker file included. A missing dir has no files.
func readTree(ctx context.Context, exec core.Exec, dir string) (map[string]string, error) {
	paths, err := find(ctx, exec, dir, "-type", "f")
	if err != nil {
		return nil, err
	}
	files := map[string]string{}
	for _, p := range paths {
		rel := strings.TrimPrefix(p, strings.TrimSuffix(dir, "/")+"/")
		content, ok, err := core.ReadFile(ctx, exec, p)
		if err != nil {
			return nil, err
		}
		if ok {
			files[rel] = content
		}
	}
	return files, nil
}

func find(ctx context.Context, exec core.Exec, dir string, args ...string) ([]string, error) {
	script := `[ -d "$1" ] || exit 0; d=$1; shift; exec find "$d" "$@"`
	res, err := exec.Run(ctx, core.ExecSpec{Command: "sh", Args: append([]string{"-c", script, "sh", dir}, args...)})
	if err != nil {
		return nil, fmt.Errorf("list %s: %w", dir, err)
	}
	if res.ExitCode != 0 {
		return nil, fmt.Errorf("list %s: exit %d: %s", dir, res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	var out []string
	for _, l := range strings.Split(res.Stdout, "\n") {
		if l != "" {
			out = append(out, l)
		}
	}
	sort.Strings(out)
	return out, nil
}

func rm(ctx context.Context, exec core.Exec, dir string) error {
	res, err := exec.Run(ctx, core.ExecSpec{Command: "rm", Args: []string{"-rf", "--", dir}})
	if err != nil {
		return fmt.Errorf("remove %s: %w", dir, err)
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("remove %s: exit %d: %s", dir, res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	return nil
}

// excludeFile returns the path of the clone's info/exclude.
func excludeFile(ctx context.Context, exec core.Exec, dir string) (string, error) {
	res, err := exec.Run(ctx, core.ExecSpec{Command: "git", Args: []string{"rev-parse", "--git-path", "info/exclude"}, Dir: dir})
	if err != nil {
		return "", fmt.Errorf("git info/exclude: %w", err)
	}
	if res.ExitCode != 0 {
		return "", fmt.Errorf("git info/exclude: exit %d: %s", res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	p := strings.TrimSpace(res.Stdout)
	if !path.IsAbs(p) {
		p = path.Join(dir, p)
	}
	return p, nil
}

// removeLines deletes one occurrence of each of lines from the file.
func removeLines(ctx context.Context, exec core.Exec, file string, lines []string) error {
	content, ok, err := core.ReadFile(ctx, exec, file)
	if err != nil || !ok {
		return err
	}
	drop := map[string]bool{}
	for _, l := range lines {
		drop[l] = true
	}
	var keep []string
	for _, l := range strings.Split(content, "\n") {
		if drop[l] {
			delete(drop, l)
			continue
		}
		keep = append(keep, l)
	}
	return core.WriteFile(ctx, exec, file, strings.Join(keep, "\n"), false)
}
