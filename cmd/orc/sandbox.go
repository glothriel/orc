package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/urfave/cli/v2"

	"orc/internal/core"
	"orc/internal/edge"
	"orc/internal/sandbox/firecracker"
	"orc/internal/sandbox/host"
	grpctransport "orc/internal/transport/grpc"
)

// sandboxConfig is edge.yaml's sandbox section: where sandboxed work runs
// and which egress services it reaches.
type sandboxConfig struct {
	// Driver is host (a process of the edge's user; the default) or
	// firecracker (a microVM).
	Driver      string            `yaml:"driver"`
	Services    []string          `yaml:"services"`
	Firecracker firecrackerConfig `yaml:"firecracker"`
}

// firecrackerConfig is the firecracker driver's setup.
type firecrackerConfig struct {
	// Assets holds firecracker, vmlinux and rootfs.ext4
	// (images/firecracker/build.sh; default ~/.orc/firecracker).
	Assets string `yaml:"assets"`
	// Image is the runner image (default orc-fc-runner).
	Image     string `yaml:"image"`
	VCPUs     int    `yaml:"vcpus"`
	MemoryMiB int    `yaml:"memory_mib"`
	// DiskSizeGiB is the writable disk per sandbox (default 20).
	DiskSizeGiB int `yaml:"disk_size_gib"`
}

// sandboxDriver returns the configured driver; its state lives under
// <root>/sandboxes.
func sandboxDriver(cfg edgeConfig) (core.SandboxDriver, error) {
	root := filepath.Join(cfg.Root, "sandboxes")
	switch cfg.Sandbox.Driver {
	case "", "host":
		return host.Driver{Root: root}, nil
	case "firecracker":
		f := cfg.Sandbox.Firecracker
		if f.Image == "" {
			f.Image = "orc-fc-runner"
		}
		return firecracker.New(firecracker.Config{GuestDir: f.Assets, InitDir: f.Assets, Image: f.Image, Root: root, VCPUs: f.VCPUs, MemoryMiB: f.MemoryMiB, DiskSizeGiB: f.DiskSizeGiB}), nil
	default:
		return nil, fmt.Errorf("config: sandbox.driver: %q is not host or firecracker", cfg.Sandbox.Driver)
	}
}

func sandboxCommand() *cli.Command {
	return &cli.Command{
		Name:  "sandbox",
		Usage: "sandboxes of an edge",
		Subcommands: []*cli.Command{{
			Name:      "run",
			Usage:     "run a command in a new sandbox of the edge's driver, with the egress services served through the CP; the sandbox is destroyed afterwards",
			ArgsUsage: "-- <command> [args...]",
			Flags: []cli.Flag{
				&cli.StringFlag{Name: "config", Value: "edge.yaml"},
				&cli.BoolFlag{Name: "debug", Usage: "debug logging"},
			},
			Action: sandboxRunAction,
		}},
	}
}

func sandboxRunAction(c *cli.Context) error {
	if c.NArg() == 0 {
		return fmt.Errorf("sandbox run: no command")
	}
	cfg, err := loadEdgeConfig(c.String("config"))
	if err != nil {
		return err
	}
	if cfg.CP.Addr == "" || cfg.CP.TokenEnv == "" {
		return fmt.Errorf("config: cp.addr and cp.token_env are required")
	}
	token := os.Getenv(cfg.CP.TokenEnv)
	if token == "" {
		return fmt.Errorf("config: environment variable %s is not set", cfg.CP.TokenEnv)
	}
	driver, err := sandboxDriver(cfg)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(c.Context, os.Interrupt, syscall.SIGTERM)
	defer stop()
	tunnel := grpctransport.NewEgressClient(cfg.CP.Addr, token)
	defer func() { _ = tunnel.Close() }()
	code, err := runInSandbox(ctx, driver, tunnel, cfg.Sandbox.Services, core.SandboxAccess{}, core.SandboxExec{Args: c.Args().Slice(), Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr}, newLogger(c))
	if err != nil {
		return err
	}
	if code != 0 {
		return cli.Exit("", code)
	}
	return nil
}

// runInSandbox runs a command in a new sandbox of driver (with the egress
// services, granted to the command with access) and destroys the sandbox.
func runInSandbox(ctx context.Context, driver core.SandboxDriver, tunnel core.EgressTunnel, services []string, access core.SandboxAccess, cmd core.SandboxExec, logger *slog.Logger) (int, error) {
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		return 0, fmt.Errorf("sandbox id: %w", err)
	}
	id := "run-" + hex.EncodeToString(b)
	sb, err := edge.ServiceDriver{Driver: driver, Tunnel: tunnel, Egress: services, Logger: logger}.Create(ctx, core.SandboxSpec{ID: id})
	if err != nil {
		return 0, err
	}
	defer func() { _ = sb.Destroy(context.WithoutCancel(ctx)) }()
	grant, err := sb.Grant(access)
	if err != nil {
		return 0, err
	}
	defer sb.Revoke(grant.Token)
	env := maps.Clone(grant.Env)
	maps.Copy(env, cmd.Env)
	cmd.Env = env
	logger.Info("sandbox started", "id", id, "services", services)
	code, err := sb.Exec(ctx, cmd)
	if err != nil {
		return 0, fmt.Errorf("sandbox run: %w", err)
	}
	return code, nil
}
