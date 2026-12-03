package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/urfave/cli/v2"

	"orc/internal/agent/result"
	"orc/internal/core"
	"orc/internal/dsl"
	"orc/internal/expr"
)

// errValidation is returned when definitions have problems.
var errValidation = errors.New("validation failed")

func newApp(stdout, stderr io.Writer) *cli.App {
	return &cli.App{
		Name:      "orc",
		Usage:     "durable workflow orchestrator for AI coding agents",
		Writer:    stdout,
		ErrWriter: stderr,
		Commands: []*cli.Command{
			devCommand(),
			cpCommand(),
			edgeCommand(),
			sandboxCommand(),
			{
				Name:      "validate",
				Usage:     "validate a definition file or a definitions directory",
				ArgsUsage: "<file|dir>",
				Flags: []cli.Flag{&cli.StringFlag{Name: "config",
					Usage: "orc.yaml: register only the integrations it configures (default: all)"}},
				Action: validateAction,
			},
			startCommand(),
			stopCommand("terminate", "stop a running instance for good"),
			stopCommand("interrupt", "stop a running instance gracefully, through its interrupted route"),
			{
				Name:  "mcp-result",
				Usage: "stdio MCP server with the submit_result tool (used by edges)",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "job", Required: true},
					&cli.StringFlag{Name: "addr", Required: true, Usage: "the collector (host:port)"},
				},
				Action: func(c *cli.Context) error {
					return result.ServeMCP(c.Context, os.Stdin, os.Stdout, c.String("job"), c.String("addr"), os.Getenv(result.KeyEnv))
				},
			},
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
	d := newDeps()
	if path := c.String("config"); path != "" {
		cfg, err := loadCPConfig(path)
		if err != nil {
			return err
		}
		if cfg.GitHub == nil {
			d.github = nil
		}
		if cfg.Jira == nil {
			d.jira = nil
		}
	}
	types, err := newNodeTypes(d)
	if err != nil {
		return err
	}
	loader := dsl.NewLoader(types, expr.New(0))
	var defs []core.Definition
	var probs []core.Problem
	if info.IsDir() {
		defs, probs, err = loader.LoadDir(path)
	} else {
		var def core.Definition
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
	for _, d := range defs {
		_, _ = fmt.Fprintf(c.App.Writer, "ok %s %s\n", d.Name, d.Hash[:12])
	}
	if len(probs) > 0 {
		return fmt.Errorf("%w: %d problem(s)", errValidation, len(probs))
	}
	return nil
}
