package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"

	"github.com/urfave/cli/v2"

	"orc/internal/secret"
	"orc/internal/sys"
	grpctransport "orc/internal/transport/grpc"
)

// version is the build's version (make build VERSION=..., set from the git
// tag in releases); workers report it when they register.
var version = "dev"

// defaultGRPCListen is the gRPC address of the CP when listen.grpc is empty.
const defaultGRPCListen = ":9090"

func cpCommand() *cli.Command {
	return &cli.Command{
		Name:   "cp",
		Usage:  "run the control plane; workers connect over gRPC",
		Flags:  append([]cli.Flag{&cli.StringFlag{Name: "config", Value: "orc.yaml"}}, startFlags()...),
		Action: cpAction,
	}
}

func workerCommand() *cli.Command {
	return &cli.Command{
		Name:  "worker",
		Usage: "run a worker connected to the control plane over gRPC",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "config", Value: "worker.yaml"},
			&cli.BoolFlag{Name: "debug", Usage: "debug logging"},
		},
		Action: workerAction,
	}
}

// workerTokens checks the workers of the config (ID and ref syntax only; no
// value is read) and returns their IDs and the lookup of their tokens. The
// lookup resolves the ref of the worker through the resolver that get returns
// at the time of the call, so an unreachable store or a resolver that is not
// there yet refuses the worker instead of stopping the control plane.
func workerTokens(cfg cpConfig, get func() *secret.Resolver) ([]string, grpctransport.TokenLookup, error) {
	refs := map[string]string{}
	var ids []string
	for _, e := range cfg.Workers {
		if e.ID == "" || e.Token == "" {
			return nil, nil, fmt.Errorf("config: every worker needs id and token")
		}
		if _, err := secret.Parse(e.Token); err != nil {
			return nil, nil, fmt.Errorf("config: worker %s: token: %w", e.ID, err)
		}
		refs[e.ID] = e.Token
		ids = append(ids, e.ID)
	}
	return ids, func(ctx context.Context, id string) (string, error) {
		r := get()
		if r == nil {
			return "", fmt.Errorf("token ref %q: the control plane is starting", refs[id])
		}
		return r.Resolve(ctx, refs[id])
	}, nil
}

// envToken returns the value of the variable an env: ref of the worker
// config names; the worker has no stores.
func envToken(key, ref string) (string, error) {
	name, err := secret.ParseEnv(ref)
	if err != nil {
		if _, perr := secret.Parse(ref); perr == nil {
			return "", fmt.Errorf("config: %s: %w (the worker has no stores)", key, err)
		}
		return "", fmt.Errorf("config: %s: %w", key, err)
	}
	v := os.Getenv(name)
	if v == "" {
		return "", fmt.Errorf("config: %s: environment variable %s is not set", key, name)
	}
	return v, nil
}

func cpAction(c *cli.Context) error {
	cfg, err := loadCPConfig(c.String("config"))
	if err != nil {
		return err
	}
	var resolver atomic.Pointer[secret.Resolver]
	ids, lookup, err := workerTokens(cfg, resolver.Load)
	if err != nil {
		return err
	}
	addr := cfg.Listen.GRPC
	if addr == "" {
		addr = defaultGRPCListen
	}
	ctx, stop := signal.NotifyContext(c.Context, os.Interrupt, syscall.SIGTERM)
	defer stop()
	logger := newLogger(c)
	server := grpctransport.NewServer(addr, ids, lookup, sys.NewClock(), logger)
	bound, err := server.Listen(ctx)
	if err != nil {
		return err
	}
	s, err := newControlPlane(ctx, cfg, server, logger)
	if err != nil {
		return err
	}
	defer s.close()
	resolver.Store(s.secrets)
	logger.Info("control plane listening", "grpc", bound)
	return s.serveCP(ctx, c)
}

func workerAction(c *cli.Context) error {
	cfg, err := loadWorkerConfig(c.String("config"))
	if err != nil {
		return err
	}
	if cfg.CP.Addr == "" || cfg.CP.Token == "" {
		return fmt.Errorf("config: cp.addr and cp.token are required")
	}
	token, err := envToken("cp.token", cfg.CP.Token)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(c.Context, os.Interrupt, syscall.SIGTERM)
	defer stop()
	egress := grpctransport.NewEgressClient(cfg.CP.Addr, token)
	defer func() { _ = egress.Close() }()
	s, err := newWorkerProcess(ctx, cfg, grpctransport.NewClient(cfg.CP.Addr, token), egress, newLogger(c))
	if err != nil {
		return err
	}
	defer s.close()
	<-ctx.Done()
	return nil
}
