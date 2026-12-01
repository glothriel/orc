// Command orc is the durable workflow orchestrator for AI coding agents.
// It is the composition root: the only package that knows concrete
// implementations.
package main

import (
	"fmt"
	"io"
	"os"
)

func main() {
	os.Exit(run(os.Args, os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if err := newApp(stdout, stderr).Run(args); err != nil {
		_, _ = fmt.Fprintln(stderr, "orc:", err)
		return 1
	}
	return 0
}
