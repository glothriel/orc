package main

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/urfave/cli/v2"

	"orc/internal/reference"
)

// buildDump is the dump of the core and the bundled plugins: definitions
// only, no config.
func buildDump() (reference.Dump, error) {
	return reference.Build(coreDefinitions(), bundledPlugins())
}

func docsCommand() *cli.Command {
	return &cli.Command{
		Name:  "docs",
		Usage: "the definitions of the core and the plugins, and the reference docs generated from them",
		Subcommands: []*cli.Command{
			{
				Name:   "dump",
				Usage:  "print the definitions as versioned JSON (no config needed)",
				Action: docsDumpAction,
			},
			{
				Name:  "generate",
				Usage: "write the reference pages and SUMMARY.md under the docs directory",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "out", Value: "docs", Usage: "the docs directory"},
					&cli.BoolFlag{Name: "check", Usage: "write nothing; list the stale files and fail when there are any"},
				},
				Action: docsGenerateAction,
			},
		},
	}
}

func docsDumpAction(c *cli.Context) error {
	d, err := buildDump()
	if err != nil {
		return fmt.Errorf("docs dump: %w", err)
	}
	enc := json.NewEncoder(c.App.Writer)
	enc.SetIndent("", "  ")
	if err := enc.Encode(d); err != nil {
		return fmt.Errorf("docs dump: %w", err)
	}
	return nil
}

func docsGenerateAction(c *cli.Context) error {
	out := c.String("out")
	files, err := generateDocs(out)
	if err != nil {
		return fmt.Errorf("docs generate: %w", err)
	}
	if c.Bool("check") {
		stale, err := reference.Stale(out, files)
		if err != nil {
			return fmt.Errorf("docs generate: %w", err)
		}
		if len(stale) == 0 {
			return nil
		}
		for _, p := range stale {
			_, _ = fmt.Fprintln(c.App.ErrWriter, "stale: "+p)
		}
		return fmt.Errorf("docs generate: %d generated file(s) are stale; run `orc docs generate` (make docs-gen)", len(stale))
	}
	changed, err := reference.Write(out, files)
	if err != nil {
		return fmt.Errorf("docs generate: %w", err)
	}
	for _, p := range changed {
		_, _ = fmt.Fprintln(c.App.Writer, "wrote "+p)
	}
	return nil
}

// generateDocs returns the generated files of the docs directory.
func generateDocs(dir string) ([]reference.File, error) {
	d, err := buildDump()
	if err != nil {
		return nil, err
	}
	return reference.Generate(d, os.DirFS(dir))
}
