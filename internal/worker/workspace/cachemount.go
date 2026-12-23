package workspace

import (
	"context"
	"fmt"
	"path"
	"sort"
	"strings"

	"orc/internal/core"
)

// The caches of a job are disks the sandbox mounts at /cache/<name> at boot.
// Absolute paths are bound by the guest at boot; the `~` and relative caches
// are bound here, per job, because the working directory is not known at boot.

// cacheRoot is where the guest mounts the disk of a cache.
const cacheRoot = "/cache/"

// exitNoDisk is the exit code of the mount script for a cache without a disk.
const exitNoDisk = 3

// mountScript binds /cache/<name> ($1) onto the target ($2), made as the
// build user; $3 is the target as /proc/self/mountinfo spells it. A cache that
// is not mounted at /cache/<name> has no disk: exit 3, nothing is done. A
// target that is a mount point already is left alone.
const mountScript = `
S="$3"
if ! P="$4" awk '$5==ENVIRON["P"]{f=1} END{exit !f}' /proc/self/mountinfo; then exit 3; fi
mkdir -p -- "$2" || exit 1
if T="$S" awk '$5==ENVIRON["T"]{f=1} END{exit !f}' /proc/self/mountinfo; then exit 0; fi
sudo mount --bind -- "$1" "$2"
`

// resolveScript prints the real path of the worktree ($1), of the target ($2)
// and the tracked files under the path ($3) of the worktree.
const resolveScript = `
realpath -- "$1" && realpath -m -- "$2" && git -C "$1" ls-files -- "$3"
`

// checkCaches checks what needs no worktree: a relative path needs a
// workspace, and in a multi-repository view it starts with the link name of a
// repository and names something inside it. links is nil without a workspace.
func checkCaches(caches map[string]string, links []string, multi bool) error {
	for _, name := range sortedNames(caches) {
		p := caches[name]
		if isAbs(p) || isHome(p) {
			continue
		}
		if links == nil {
			return fmt.Errorf("cache %s: relative path %q needs a workspace", name, p)
		}
		if !multi {
			continue
		}
		first, rest, _ := strings.Cut(path.Clean(p), "/")
		if !contains(links, first) {
			return fmt.Errorf("cache %s: path %q must start with a repository link name (%s)", name, p, strings.Join(links, ", "))
		}
		if rest == "" {
			return fmt.Errorf("cache %s: path %q is a whole worktree", name, p)
		}
	}
	return nil
}

// cacheTarget is one bind mount: the cache name and the directory it covers.
type cacheTarget struct{ name, dir string }

// mountCaches mounts the non-absolute caches that belong to one worktree wt
// (link is its link name in a multi-repository view): the relative ones in it
// and, with home, the `~` ones. It checks every path before the first mount.
func mountCaches(ctx context.Context, exec core.Exec, caches map[string]string, wt, link string, multi, home bool) error {
	var targets []cacheTarget
	var homeDir string
	for _, name := range sortedNames(caches) {
		p := caches[name]
		switch {
		case isAbs(p):
		case isHome(p):
			if !home {
				continue
			}
			if homeDir == "" {
				res, err := exec.Run(ctx, core.ExecSpec{Command: "sh", Args: []string{"-c", `printf %s "$HOME"`}})
				if err != nil {
					return fmt.Errorf("cache %s: the home of the build user: %w", name, err)
				}
				if res.ExitCode != 0 || strings.TrimSpace(res.Stdout) == "" {
					return fmt.Errorf("cache %s: the home of the build user is unknown: %s", name, res.Stderr)
				}
				homeDir = strings.TrimSpace(res.Stdout)
			}
			targets = append(targets, cacheTarget{name, path.Join(homeDir, strings.TrimPrefix(p, "~"))})
		default:
			rel := path.Clean(p)
			if multi {
				first, rest, _ := strings.Cut(rel, "/")
				if first != link {
					continue
				}
				rel = rest
			}
			dir, err := checkRelative(ctx, exec, name, wt, rel)
			if err != nil {
				return err
			}
			targets = append(targets, cacheTarget{name, dir})
		}
	}
	for _, t := range targets {
		if err := bind(ctx, exec, t); err != nil {
			return err
		}
	}
	return nil
}

// checkRelative returns the real directory of a relative cache path rel in
// the worktree wt. It fails when the real path leaves the worktree (a
// symlink) or when files of the repository are tracked at or under it.
func checkRelative(ctx context.Context, exec core.Exec, name, wt, rel string) (string, error) {
	res, err := exec.Run(ctx, core.ExecSpec{Command: "sh", Args: []string{"-c", resolveScript, "sh", wt, path.Join(wt, rel), rel}})
	if err != nil {
		return "", fmt.Errorf("cache %s: %w", name, err)
	}
	if res.ExitCode != 0 {
		return "", fmt.Errorf("cache %s: check %q: exit %d: %s", name, rel, res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	lines := strings.Split(strings.TrimRight(res.Stdout, "\n"), "\n")
	if len(lines) < 2 {
		return "", fmt.Errorf("cache %s: check %q: unexpected output", name, rel)
	}
	realWt, dir := lines[0], lines[1]
	if dir == realWt || !strings.HasPrefix(dir, realWt+"/") {
		return "", fmt.Errorf("cache %s: path %q leaves the worktree (a symlink?)", name, rel)
	}
	if len(lines) > 2 && lines[2] != "" {
		return "", fmt.Errorf("cache %s: path %q hides tracked files such as %s", name, rel, lines[2])
	}
	return dir, nil
}

// bind binds the cache's disk onto the target; a cache without a disk is
// skipped and stays a plain directory.
func bind(ctx context.Context, exec core.Exec, t cacheTarget) error {
	src := cacheRoot + t.name
	res, err := exec.Run(ctx, core.ExecSpec{Command: "sh", Args: []string{"-c", mountScript, "sh", src, t.dir, escapeMountinfo(t.dir), escapeMountinfo(src)}})
	if err != nil {
		return fmt.Errorf("cache %s: mount at %s: %w", t.name, t.dir, err)
	}
	if res.ExitCode == exitNoDisk {
		return nil
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("cache %s: mount at %s: exit %d: %s", t.name, t.dir, res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	return nil
}

// MountHomeCaches mounts the `~` caches of a job without a workspace; a
// relative path fails, as it has nothing to be relative to.
func MountHomeCaches(ctx context.Context, exec core.Exec, caches map[string]string) error {
	if len(caches) == 0 {
		return nil
	}
	if err := checkCaches(caches, nil, false); err != nil {
		return err
	}
	return mountCaches(ctx, exec, caches, "", "", false, true)
}

// unmountCaches unmounts every mount at or under dir, the deepest first. A
// failed unmount is an error: the directory must not be removed over a mount.
func unmountCaches(ctx context.Context, exec core.Exec, dir string) error {
	res, err := exec.Run(ctx, core.ExecSpec{Command: "sh", Args: []string{"-c",
		`D="$1" awk 'BEGIN{d=ENVIRON["D"]} $5==d || index($5, d "/")==1 {print $5}' /proc/self/mountinfo`, "sh", escapeMountinfo(dir)}})
	if err != nil {
		return fmt.Errorf("list mounts of %s: %w", dir, err)
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("list mounts of %s: exit %d: %s", dir, res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	var mounts []string
	for _, l := range strings.Split(res.Stdout, "\n") {
		if l != "" {
			mounts = append(mounts, unescapeMountinfo(l))
		}
	}
	sort.Slice(mounts, func(i, j int) bool { return len(mounts[i]) > len(mounts[j]) })
	for _, m := range mounts {
		r, err := exec.Run(ctx, core.ExecSpec{Command: "sudo", Args: []string{"umount", "--", m}})
		if err != nil {
			return fmt.Errorf("unmount %s: %w", m, err)
		}
		if r.ExitCode != 0 {
			return fmt.Errorf("unmount %s: exit %d: %s", m, r.ExitCode, strings.TrimSpace(r.Stderr))
		}
	}
	return nil
}

// escapeMountinfo spells a path as /proc/self/mountinfo does.
func escapeMountinfo(p string) string {
	return strings.NewReplacer(`\`, `\134`, " ", `\040`, "\t", `\011`, "\n", `\012`).Replace(p)
}

func unescapeMountinfo(p string) string {
	return strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`).Replace(p)
}

func isAbs(p string) bool  { return strings.HasPrefix(p, "/") }
func isHome(p string) bool { return p == "~" || strings.HasPrefix(p, "~/") }

func sortedNames(caches map[string]string) []string {
	names := make([]string, 0, len(caches))
	for n := range caches {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

func contains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}
