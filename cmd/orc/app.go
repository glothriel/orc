package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"

	"github.com/urfave/cli/v2"

	"orc/internal/core"
	"orc/internal/dsl"
	"orc/internal/manifests"
	"orc/internal/nodes"
	"orc/internal/plugin"
	"orc/internal/scriptplugin"
)

// errValidation is returned when workflows have problems.
var errValidation = errors.New("validation failed")

func newApp(stdout, stderr io.Writer) *cli.App {
	return &cli.App{
		Name:      "orc",
		Version:   version,
		Usage:     "durable workflow orchestrator for AI coding agents",
		Writer:    stdout,
		ErrWriter: stderr,
		Action: func(c *cli.Context) error {
			if c.Args().Present() {
				return fmt.Errorf("unknown command %q", c.Args().First())
			}
			return cli.ShowAppHelp(c)
		},
		Commands: []*cli.Command{
			devCommand(),
			docsCommand(),
			cpCommand(),
			workerCommand(),
			sandboxCommand(),
			{
				Name:      "validate",
				Usage:     "validate a workflow file or a workflows directory",
				ArgsUsage: "<file|dir>",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "config",
						Usage: "orc.yaml: register only the integrations it configures, compile its proxy scripts (default: all)"},
					&cli.StringFlag{Name: "worker",
						Usage: "worker.yaml (with --config): check that the control plane has every proxy the worker names"},
				},
				Action: validateAction,
			},
			testCommand(),
			startCommand(),
			stopCommand("terminate", "stop a running workflow run for good"),
			stopCommand("interrupt", "stop a running workflow run gracefully, through its interrupted route"),
		},
	}
}

func validateAction(c *cli.Context) error {
	if c.NArg() != 1 {
		return fmt.Errorf("validate: expected one <file|dir> argument, got %d", c.NArg())
	}
	path := c.Args().First()
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("validate: %w", err)
	}
	if c.String("worker") != "" && c.String("config") == "" {
		return errors.New("validate: --worker needs --config")
	}
	off := newOffline()
	manifestsName := "manifests"
	var files func() (nodes.RepoFiles, error)
	var checks dsl.Checks
	if path := c.String("config"); path != "" {
		cfg, err := loadCPConfig(path)
		if err != nil {
			return err
		}
		var workerCfg *workerConfig
		if ep := c.String("worker"); ep != "" {
			ec, err := loadWorkerConfig(ep)
			if err != nil {
				return err
			}
			if err := checkWorkerProxies(cfg, ec); err != nil {
				return fmt.Errorf("validate: %w", err)
			}
			if err := scriptplugin.CheckWorkerConfig(cfg.script, ec.Plugins); err != nil {
				return fmt.Errorf("validate: worker config %s: %w", ep, err)
			}
			workerCfg = &ec
		}
		checks = egressChecks(cfg, workerCfg)
		if rel, err := filepath.Rel(cfg.WorkflowsDir, cfg.ManifestsDir); err == nil {
			manifestsName = rel
		}
		names := make([]string, 0, len(cfg.Plugins))
		for n := range cfg.Plugins {
			names = append(names, n)
		}
		off.d.plugins = offlineNodeTypes(newPluginRegistry(cfg.script), cfg.Plugins, names)
		if hasGitHost(newPluginRegistry(cfg.script), names) {
			files = func() (nodes.RepoFiles, error) { return gitHostFiles(cfg) }
		}
		off.hint = unknownTypeHint(newPluginRegistry(cfg.script), cfg.Plugins)
		off.eventTypes = offlineEventTypes(newPluginRegistry(cfg.script), cfg.Plugins, names)
	}
	types, err := newNodeTypes(off.d)
	if err != nil {
		return err
	}
	loader := off.loader(types).WithChecks(checks)
	var defs []core.Workflow
	var probs []core.Problem
	if info.IsDir() {
		defs, probs, err = loader.LoadDir(path)
	} else {
		var def core.Workflow
		def, probs, err = loader.LoadFile(path)
		if len(probs) == 0 {
			defs = append(defs, def)
		}
	}
	if err != nil {
		return fmt.Errorf("validate: %w", err)
	}
	dir := path
	if !info.IsDir() {
		dir = filepath.Dir(path)
	}
	for _, p := range probs {
		p.File = filepath.Join(dir, p.File)
		_, _ = fmt.Fprintln(c.App.ErrWriter, p.String())
	}
	if info.IsDir() {
		for _, p := range validateManifests(c, filepath.Join(path, manifestsName), files) {
			_, _ = fmt.Fprintln(c.App.ErrWriter, p.String())
			probs = append(probs, p)
		}
	}
	for _, d := range defs {
		_, _ = fmt.Fprintf(c.App.Writer, "ok %s %s\n", d.Name, d.Hash[:12])
	}
	if len(probs) > 0 {
		return fmt.Errorf("%w: %d problem(s)", errValidation, len(probs))
	}
	return nil
}

var manifestLine = regexp.MustCompile(`\[(\d+):\d+\]`)

// validateManifests checks the central manifests under dir (absent: none),
// prints their problems and, with files, warns about repositories that
// also carry .orc/repo.yaml (the repository file wins). It returns the
// problems; warnings do not count.
func validateManifests(c *cli.Context, dir string, newFiles func() (nodes.RepoFiles, error)) []core.Problem {
	w := c.App.ErrWriter
	md := manifests.NewDir(dir)
	repos, err := md.List()
	if err != nil {
		return []core.Problem{{File: dir, Line: 1, Message: err.Error()}}
	}
	var probs []core.Problem
	var valid []string
	for _, repo := range repos {
		file := filepath.Join(dir, repo+".yaml")
		src, found, err := md.Read(context.Background(), repo)
		if err != nil || !found {
			msg := "cannot be read"
			if err != nil {
				msg = err.Error()
			}
			probs = append(probs, core.Problem{File: file, Line: 1, Message: msg})
			continue
		}
		if _, err := dsl.ParseManifest(src); err != nil {
			line := 1
			if m := manifestLine.FindStringSubmatch(err.Error()); m != nil {
				line, _ = strconv.Atoi(m[1])
			}
			probs = append(probs, core.Problem{File: file, Line: line, Message: err.Error()})
			continue
		}
		valid = append(valid, repo)
	}
	if len(valid) == 0 || newFiles == nil {
		return probs
	}
	files, filesErr := newFiles()
	if filesErr != nil {
		_, _ = fmt.Fprintf(w, "warning: repository manifests not compared with the repositories: %v\n", filesErr)
		return probs
	}
	for _, repo := range valid {
		_, err := files.Read(context.Background(), repo, "", nodes.ManifestPath)
		switch {
		case err == nil:
			_, _ = fmt.Fprintf(w, "warning: %s has %s and a central manifest; the repository file is used\n", repo, nodes.ManifestPath)
		case errors.Is(err, core.ErrNotFound):
		default:
			_, _ = fmt.Fprintf(w, "warning: %s: cannot read %s: %v\n", repo, nodes.ManifestPath, err)
		}
	}
	return probs
}

// hasGitHost reports whether a named plugin has a git host.
func hasGitHost(reg *plugin.Registry, names []string) bool {
	for _, n := range names {
		if p, ok := reg.Get(n); ok && p.Offline(nil).HasGitHost {
			return true
		}
	}
	return false
}
