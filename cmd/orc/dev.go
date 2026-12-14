package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/urfave/cli/v2"

	"orc/internal/core"
	durabledbos "orc/internal/durable/dbos"
)

// errWorkflowRunFailed is returned by orc dev --exit for a failed workflow run.
var errWorkflowRunFailed = errors.New("workflow run failed")

// startFlags start one workflow run without the HTTP API (orc dev, orc cp).
func startFlags() []cli.Flag {
	return []cli.Flag{
		&cli.StringFlag{Name: "start", Usage: "start a workflow run of this workflow after launch"},
		&cli.StringFlag{Name: "subject", Usage: "subject of the started workflow run"},
		&cli.StringSliceFlag{Name: "input", Usage: "input of the started workflow run, k=v (v as JSON when valid)"},
		&cli.BoolFlag{Name: "exit", Usage: "exit when the started workflow run finishes"},
		&cli.BoolFlag{Name: "debug", Usage: "debug logging"},
	}
}

func devCommand() *cli.Command {
	return &cli.Command{
		Name:  "dev",
		Usage: "run the control plane and a worker in one process (in-process transport)",
		Flags: append([]cli.Flag{
			&cli.StringFlag{Name: "config", Value: "orc.yaml"},
			&cli.StringFlag{Name: "worker", Value: "worker.yaml"},
		}, startFlags()...),
		Action: devAction,
	}
}

// newLogger returns the process logger (debug with --debug).
func newLogger(c *cli.Context) *slog.Logger {
	level := slog.LevelInfo
	if c.Bool("debug") {
		level = slog.LevelDebug
	}
	return slog.New(slog.NewTextHandler(c.App.ErrWriter, &slog.HandlerOptions{Level: level}))
}

func devAction(c *cli.Context) error {
	cpCfg, err := loadCPConfig(c.String("config"))
	if err != nil {
		return err
	}
	workerCfg, err := loadWorkerConfig(c.String("worker"))
	if err != nil {
		return err
	}
	if err := checkWorkerProxies(cpCfg, workerCfg); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(c.Context, os.Interrupt, syscall.SIGTERM)
	defer stop()
	s, err := newSystem(ctx, cpCfg, workerCfg, newLogger(c))
	if err != nil {
		return err
	}
	defer s.close()
	return s.serveCP(ctx, c)
}

// serveCP launches the host, optionally starts one workflow run (--start) and
// runs until ctx is done or, with --exit, until that workflow run finishes.
func (s *system) serveCP(ctx context.Context, c *cli.Context) error {
	if err := s.launch(ctx); err != nil {
		return err
	}
	name := c.String("start")
	if name == "" {
		<-ctx.Done()
		return nil
	}
	input, err := parseInput(c.StringSlice("input"))
	if err != nil {
		return err
	}
	id, err := s.start(ctx, name, c.String("subject"), input)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(c.App.Writer, "started %s\n", id)
	if !c.Bool("exit") {
		<-ctx.Done()
		return nil
	}
	return s.report(ctx, c, id)
}

func parseInput(kvs []string) (map[string]any, error) {
	input := map[string]any{}
	for _, kv := range kvs {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			return nil, fmt.Errorf("input %q: expected k=v", kv)
		}
		var js any
		if err := json.Unmarshal([]byte(v), &js); err == nil {
			input[k] = js
		} else {
			input[k] = v
		}
	}
	return input, nil
}

// launch resumes workflow runs, starts the event pipeline and, with
// listen.http, the HTTP server (API, webhooks, /healthz).
func (s *system) launch(ctx context.Context) error {
	_, dbosURL := devPaths(s.cpCfg.DataDir)
	if err := durabledbos.MigrateWorkerKeys(ctx, dbosURL); err != nil {
		return err
	}
	if err := s.host.Launch(ctx); err != nil {
		return fmt.Errorf("launch: %w", err)
	}
	s.startEvents(ctx, s.logger)
	if s.cpCfg.Listen.HTTP == "" {
		return nil
	}
	h, err := s.httpHandler(s.cpCfg, s.logger)
	if err != nil {
		return err
	}
	addr, err := s.listenHTTP(s.cpCfg.Listen.HTTP, h)
	if err != nil {
		return err
	}
	s.logger.Info("http listening", "addr", addr)
	return nil
}

// start starts a workflow run of the latest workflow with a name.
func (s *system) start(ctx context.Context, name, subject string, input map[string]any) (string, error) {
	return s.events.starter.Start(ctx, core.StartRequest{Workflow: name, Subject: subject, Input: input})
}

// report waits for a workflow run and prints its status and output.
func (s *system) report(ctx context.Context, c *cli.Context, id string) error {
	if err := s.host.Wait(ctx, id); err != nil {
		return err
	}
	inst, err := s.db.WorkflowRuns().Get(ctx, id)
	if err != nil {
		return fmt.Errorf("report: %w", err)
	}
	out, _ := json.Marshal(inst.Output)
	_, _ = fmt.Fprintf(c.App.Writer, "workflow run %s %s %s\n", id, inst.Status, out)
	if inst.Status != core.WorkflowRunSuccess {
		return fmt.Errorf("%w: %s: %s", errWorkflowRunFailed, id, inst.Error)
	}
	return nil
}

// devPaths are the data files of orc dev.
func devPaths(dataDir string) (orcDB, dbosURL string) {
	return filepath.Join(dataDir, "orc.db"), "sqlite:" + filepath.Join(dataDir, "dbos.db")
}
