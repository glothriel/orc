package main

import (
	"errors"
	"fmt"

	"github.com/urfave/cli/v2"

	"orc/internal/wftest/js"
)

// errTestsFailed is returned when a test fails, a test file does not load or
// no test file is found.
var errTestsFailed = errors.New("tests failed")

func testCommand() *cli.Command {
	return &cli.Command{
		Name:      "test",
		Usage:     "run the workflow tests (*.test.js) of files and directories, offline",
		ArgsUsage: "<file|dir>...",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "config",
				Usage: "orc.yaml: register the node types of the plugins, extensions and script plugins it configures (default: every bundled plugin)"},
		},
		Action: testAction,
	}
}

func testAction(c *cli.Context) error {
	if c.NArg() < 1 {
		return errors.New("test: expected at least one <file|dir> argument")
	}
	paths := c.Args().Slice()
	off := newOffline()
	if path := c.String("config"); path != "" {
		cfg, err := loadCPConfig(path)
		if err != nil {
			return fmt.Errorf("test: %w", err)
		}
		off.applyConfig(cfg)
	}
	files, err := js.Discover(paths)
	if err != nil {
		return fmt.Errorf("test: %w", err)
	}
	if len(files) == 0 {
		return fmt.Errorf("%w: no %s file under %v", errTestsFailed, js.TestSuffix, paths)
	}
	root, err := js.Root(paths)
	if err != nil {
		return fmt.Errorf("test: %w", err)
	}
	loader, err := off.testLoader()
	if err != nil {
		return fmt.Errorf("test: %w", err)
	}
	rt, err := js.NewRuntime(root, js.Config{Loader: loader, Types: off.testTypes(), Paths: paths}, js.Options{})
	if err != nil {
		return fmt.Errorf("test: %w", err)
	}
	w := c.App.Writer
	passed, failed := 0, 0
	for _, r := range rt.Run(files) {
		switch {
		case r.Name == "":
			failed++
			_, _ = fmt.Fprintf(w, "FAIL %s:%d: %s\n", r.File, r.Line, r.Err)
		case r.Passed():
			passed++
			_, _ = fmt.Fprintf(w, "ok   %s: %s\n", r.File, r.Name)
		default:
			failed++
			_, _ = fmt.Fprintf(w, "FAIL %s:%d: %s: %s\n", r.File, r.Line, r.Name, r.Err)
		}
	}
	_, _ = fmt.Fprintf(w, "%d passed, %d failed\n", passed, failed)
	if failed > 0 {
		return fmt.Errorf("%w: %d failed", errTestsFailed, failed)
	}
	return nil
}
