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
)

// errInstanceFailed is returned by orc dev --exit for a failed instance.
var errInstanceFailed = errors.New("instance failed")

// startFlags start one instance without the HTTP API (orc dev, orc cp).
func startFlags() []cli.Flag {
	return []cli.Flag{
		&cli.StringFlag{Name: "start", Usage: "start an instance of this definition after launch"},
		&cli.StringFlag{Name: "subject", Usage: "subject of the started instance"},
		&cli.StringSliceFlag{Name: "input", Usage: "input of the started instance, k=v (v as JSON when valid)"},
		&cli.BoolFlag{Name: "exit", Usage: "exit when the started instance finishes"},
		&cli.BoolFlag{Name: "debug", Usage: "debug logging"},
	}
}

func devCommand() *cli.Command {
	return &cli.Command{
		Name:  "dev",
		Usage: "run the control plane and an edge in one process (in-process transport)",
		Flags: append([]cli.Flag{
			&cli.StringFlag{Name: "config", Value: "orc.yaml"},
			&cli.StringFlag{Name: "edge", Value: "edge.yaml"},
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
	edgeCfg, err := loadEdgeConfig(c.String("edge"))
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(c.Context, os.Interrupt, syscall.SIGTERM)
	defer stop()
	s, err := newSystem(ctx, cpCfg, edgeCfg, newLogger(c))
	if err != nil {
		return err
	}
	defer s.close()
	return s.serveCP(ctx, c)
}

// serveCP launches the host, optionally starts one instance (--start) and
// runs until ctx is done or, with --exit, until that instance finishes.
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

// launch resumes instances, starts the event pipeline and, with
// listen.http, the HTTP server (API, webhooks, /healthz).
func (s *system) launch(ctx context.Context) error {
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

// start starts an instance of the latest definition with a name.
func (s *system) start(ctx context.Context, name, subject string, input map[string]any) (string, error) {
	return s.events.starter.Start(ctx, core.StartRequest{Definition: name, Subject: subject, Input: input})
}

// report waits for an instance and prints its status and output.
func (s *system) report(ctx context.Context, c *cli.Context, id string) error {
	if err := s.host.Wait(ctx, id); err != nil {
		return err
	}
	inst, err := s.db.Instances().Get(ctx, id)
	if err != nil {
		return fmt.Errorf("report: %w", err)
	}
	out, _ := json.Marshal(inst.Output)
	_, _ = fmt.Fprintf(c.App.Writer, "instance %s %s %s\n", id, inst.Status, out)
	if inst.Status != core.InstanceSuccess {
		return fmt.Errorf("%w: %s: %s", errInstanceFailed, id, inst.Error)
	}
	return nil
}

// devPaths are the data files of orc dev.
func devPaths(dataDir string) (orcDB, dbosURL string) {
	return filepath.Join(dataDir, "orc.db"), "sqlite:" + filepath.Join(dataDir, "dbos.db")
}
