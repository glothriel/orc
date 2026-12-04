package main

import (
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/urfave/cli/v2"

	"orc/internal/sys"
	grpctransport "orc/internal/transport/grpc"
)

// version is the build's version (make build VERSION=..., set from the git
// tag in releases); edges report it when they register.
var version = "dev"

// defaultGRPCListen is the gRPC address of the CP when listen.grpc is empty.
const defaultGRPCListen = ":9090"

func cpCommand() *cli.Command {
	return &cli.Command{
		Name:   "cp",
		Usage:  "run the control plane; edges connect over gRPC",
		Flags:  append([]cli.Flag{&cli.StringFlag{Name: "config", Value: "orc.yaml"}}, startFlags()...),
		Action: cpAction,
	}
}

func edgeCommand() *cli.Command {
	return &cli.Command{
		Name:  "edge",
		Usage: "run an edge connected to the control plane over gRPC",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "config", Value: "edge.yaml"},
			&cli.BoolFlag{Name: "debug", Usage: "debug logging"},
		},
		Action: edgeAction,
	}
}

// edgeTokens reads the bearer token of every configured edge from its
// token_env variable.
func edgeTokens(cfg cpConfig) (map[string]string, error) {
	tokens := map[string]string{}
	for _, e := range cfg.Edges {
		if e.ID == "" || e.TokenEnv == "" {
			return nil, fmt.Errorf("config: every edge needs id and token_env")
		}
		t := os.Getenv(e.TokenEnv)
		if t == "" {
			return nil, fmt.Errorf("config: edge %s: environment variable %s is not set", e.ID, e.TokenEnv)
		}
		tokens[e.ID] = t
	}
	return tokens, nil
}

func cpAction(c *cli.Context) error {
	cfg, err := loadCPConfig(c.String("config"))
	if err != nil {
		return err
	}
	tokens, err := edgeTokens(cfg)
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
	server := grpctransport.NewServer(addr, tokens, sys.NewClock(), logger)
	bound, err := server.Listen(ctx)
	if err != nil {
		return err
	}
	s, err := newControlPlane(ctx, cfg, server, logger)
	if err != nil {
		return err
	}
	defer s.close()
	logger.Info("control plane listening", "grpc", bound)
	return s.serveCP(ctx, c)
}

func edgeAction(c *cli.Context) error {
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
	ctx, stop := signal.NotifyContext(c.Context, os.Interrupt, syscall.SIGTERM)
	defer stop()
	egress := grpctransport.NewEgressClient(cfg.CP.Addr, token)
	defer func() { _ = egress.Close() }()
	s, err := newEdgeProcess(ctx, cfg, grpctransport.NewClient(cfg.CP.Addr, token), egress, newLogger(c))
	if err != nil {
		return err
	}
	defer s.close()
	<-ctx.Done()
	return nil
}
