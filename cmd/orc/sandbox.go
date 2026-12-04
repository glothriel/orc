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
	"orc/internal/sandbox/firecracker/artifact"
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
	// GuestImage is the guest rootfs artifact: a registry reference or
	// local:<name> (default ghcr.io/glothriel/orc/guest:<version>, local:guest
	// for a dev build).
	GuestImage string `yaml:"guest_image"`
	// InitImage is the kernel and initrd artifact (default
	// ghcr.io/glothriel/orc/guest-init:<version>, local:guest-init for dev).
	InitImage string `yaml:"init_image"`
	// Cache is the artifact cache (default ~/.orc/artifacts).
	Cache string `yaml:"cache"`
	// Image is the runner image (default ghcr.io/glothriel/orc/fc-runner:<version>,
	// orc-fc-runner for a dev build).
	Image     string `yaml:"image"`
	VCPUs     int    `yaml:"vcpus"`
	MemoryMiB int    `yaml:"memory_mib"`
	// DiskSizeGiB is the writable disk per sandbox (default 20).
	DiskSizeGiB int `yaml:"disk_size_gib"`
}

const registryPrefix = "ghcr.io/glothriel/orc/"

// withDefaults fills the empty keys: registry references of the release
// version, or local entries and the local runner image for a dev build.
func (f firecrackerConfig) withDefaults(version string) firecrackerConfig {
	dev := version == "dev"
	def := func(v *string, release, local string) {
		if *v != "" {
			return
		}
		if dev {
			*v = local
		} else {
			*v = release
		}
	}
	def(&f.GuestImage, registryPrefix+"guest:"+version, "local:guest")
	def(&f.InitImage, registryPrefix+"guest-init:"+version, "local:guest-init")
	def(&f.Image, registryPrefix+"fc-runner:"+version, "orc-fc-runner")
	if f.Cache == "" {
		f.Cache = resolvePath("", "~/.orc/artifacts")
	}
	return f
}

// pullArtifacts resolves both artifacts into the cache and returns their
// directories.
func pullArtifacts(ctx context.Context, f firecrackerConfig, logger *slog.Logger) (guestDir, initDir string, err error) {
	p := &artifact.Puller{Cache: artifact.Cache{Dir: f.Cache}, Logger: logger}
	if guestDir, err = p.Guest(ctx, f.GuestImage); err != nil {
		return "", "", fmt.Errorf("sandbox.firecracker.guest_image: %w", err)
	}
	if initDir, err = p.Init(ctx, f.InitImage); err != nil {
		return "", "", fmt.Errorf("sandbox.firecracker.init_image: %w", err)
	}
	return guestDir, initDir, nil
}

// sandboxDriver returns the configured driver; its state lives under
// <root>/sandboxes. The firecracker driver's artifacts are pulled here.
func sandboxDriver(ctx context.Context, cfg edgeConfig, logger *slog.Logger) (core.SandboxDriver, error) {
	root := filepath.Join(cfg.Root, "sandboxes")
	switch cfg.Sandbox.Driver {
	case "", "host":
		f := cfg.Sandbox.Firecracker
		if f.GuestImage != "" || f.InitImage != "" {
			logger.Warn("sandbox.firecracker.guest_image and init_image are ignored by the host driver")
		}
		return host.Driver{Root: root}, nil
	case "firecracker":
		f := cfg.Sandbox.Firecracker.withDefaults(version)
		guestDir, initDir, err := pullArtifacts(ctx, f, logger)
		if err != nil {
			return nil, err
		}
		return firecracker.New(firecracker.Config{GuestDir: guestDir, InitDir: initDir, Image: f.Image, Root: root, VCPUs: f.VCPUs, MemoryMiB: f.MemoryMiB, DiskSizeGiB: f.DiskSizeGiB}), nil
	default:
		return nil, fmt.Errorf("config: sandbox.driver: %q is not host or firecracker", cfg.Sandbox.Driver)
	}
}

func sandboxCommand() *cli.Command {
	return &cli.Command{
		Name:  "sandbox",
		Usage: "sandboxes of an edge",
		Subcommands: []*cli.Command{{
			Name:  "pull",
			Usage: "resolve and pull the firecracker guest and init artifacts into the cache and print the cache directory and digests",
			Flags: []cli.Flag{
				&cli.StringFlag{Name: "config", Value: "edge.yaml"},
				&cli.BoolFlag{Name: "debug", Usage: "debug logging"},
			},
			Action: sandboxPullAction,
		}, {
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

func sandboxPullAction(c *cli.Context) error {
	cfg, err := loadEdgeConfig(c.String("config"))
	if err != nil {
		return err
	}
	if cfg.Sandbox.Driver != "firecracker" {
		return fmt.Errorf("sandbox pull: sandbox.driver is %q, not firecracker", cfg.Sandbox.Driver)
	}
	f := cfg.Sandbox.Firecracker.withDefaults(version)
	guestDir, initDir, err := pullArtifacts(c.Context, f, newLogger(c))
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(c.App.Writer, "cache: %s\nguest: %s\ninit: %s\n", f.Cache, filepath.Base(guestDir), filepath.Base(initDir))
	return nil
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
	driver, err := sandboxDriver(c.Context, cfg, newLogger(c))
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
