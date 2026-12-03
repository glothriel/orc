//go:build linux

// Command orc-guest runs inside a Firecracker sandbox (started by the
// guest's init): it forwards the services to the host over vsock and runs
// the host's commands. See internal/sandbox/firecracker.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"orc/internal/sandbox/firecracker"
)

func main() {
	cmdline, err := os.ReadFile("/proc/cmdline")
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "orc-guest:", err)
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if err := firecracker.ServeGuest(ctx, string(cmdline), logger); err != nil {
		logger.Error("orc-guest", "error", err)
		os.Exit(1)
	}
}
