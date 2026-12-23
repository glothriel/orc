// Command covercheck enforces per-package line coverage thresholds on a
// Go cover profile (merged across test binaries, as produced with
// -coverpkg).
package main

import (
	"bufio"
	"flag"
	"fmt"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
)

const module = "orc/"

// strict packages need 85%; every other package under internal/ needs 70%.
func threshold(pkg string) float64 {
	for _, p := range []string{"internal/engine", "internal/dsl", "internal/expr", "internal/events"} {
		if pkg == module+p {
			return 85
		}
	}
	return 70
}

func excluded(pkg string) bool {
	// internal/sandbox/firecracker needs KVM and docker to run for real: its
	// integration tests skip on CI, so it has no threshold; the same holds for
	// its test helper fctest, which only those tests call
	return !strings.HasPrefix(pkg, module+"internal/") || strings.HasSuffix(pkg, "/mocks") ||
		pkg == module+"internal/sandbox/firecracker" || pkg == module+"internal/sandbox/firecracker/fctest"
}

type block struct {
	stmts   int
	covered bool
}

func main() {
	profile := flag.String("profile", "coverage.out", "cover profile")
	flag.Parse()
	if err := check(*profile); err != nil {
		fmt.Fprintln(os.Stderr, "covercheck:", err)
		os.Exit(1)
	}
}

func check(profile string) error {
	f, err := os.Open(profile)
	if err != nil {
		return fmt.Errorf("open profile: %w", err)
	}
	defer func() { _ = f.Close() }()
	blocks := map[string]*block{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "mode:") || line == "" {
			continue
		}
		// file.go:l.c,l.c stmts count
		fields := strings.Fields(line)
		if len(fields) != 3 {
			return fmt.Errorf("bad profile line %q", line)
		}
		stmts, err1 := strconv.Atoi(fields[1])
		count, err2 := strconv.Atoi(fields[2])
		if err1 != nil || err2 != nil {
			return fmt.Errorf("bad profile line %q", line)
		}
		b, ok := blocks[fields[0]]
		if !ok {
			b = &block{stmts: stmts}
			blocks[fields[0]] = b
		}
		b.covered = b.covered || count > 0
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("read profile: %w", err)
	}
	total, covered := map[string]int{}, map[string]int{}
	for key, b := range blocks {
		file := key[:strings.LastIndex(key, ":")]
		if strings.HasSuffix(file, ".pb.go") { // generated protobuf code
			continue
		}
		pkg := path.Dir(file)
		total[pkg] += b.stmts
		if b.covered {
			covered[pkg] += b.stmts
		}
	}
	pkgs := make([]string, 0, len(total))
	for p := range total {
		pkgs = append(pkgs, p)
	}
	sort.Strings(pkgs)
	failed := 0
	for _, p := range pkgs {
		if excluded(p) || total[p] == 0 {
			continue
		}
		pct := 100 * float64(covered[p]) / float64(total[p])
		status := "ok"
		if pct < threshold(p) {
			status = "FAIL"
			failed++
		}
		fmt.Printf("%-4s %-40s %6.1f%% (min %.0f%%)\n", status, strings.TrimPrefix(p, module), pct, threshold(p))
	}
	if failed > 0 {
		return fmt.Errorf("%d package(s) below the coverage threshold", failed)
	}
	return nil
}
