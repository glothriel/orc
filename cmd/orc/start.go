package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/urfave/cli/v2"
)

func startCommand() *cli.Command {
	return &cli.Command{
		Name:      "start",
		Usage:     "start an instance through the control plane API (POST /api/instances)",
		ArgsUsage: "<definition>",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "subject"},
			&cli.StringSliceFlag{Name: "input", Usage: "k=v (v as JSON when valid)"},
			&cli.StringFlag{Name: "url", Value: "http://localhost:8080", Usage: "control plane HTTP address"},
			&cli.StringFlag{Name: "username", Value: "admin"},
			&cli.StringFlag{Name: "password-env", Value: "ORC_UI_PASSWORD", Usage: "environment variable holding the password"},
		},
		Action: startAction,
	}
}

func startAction(c *cli.Context) error {
	if c.NArg() != 1 {
		return fmt.Errorf("start: expected one <definition> argument, got %d", c.NArg())
	}
	input, err := parseInput(c.StringSlice("input"))
	if err != nil {
		return err
	}
	body, err := json.Marshal(map[string]any{"definition": c.Args().First(), "subject": c.String("subject"), "input": input})
	if err != nil {
		return fmt.Errorf("start: %w", err)
	}
	req, err := http.NewRequestWithContext(c.Context, http.MethodPost, strings.TrimRight(c.String("url"), "/")+"/api/instances", bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("start: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.SetBasicAuth(c.String("username"), os.Getenv(c.String("password-env")))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("start: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	var res struct {
		ID    string `json:"id"`
		Error string `json:"error"`
	}
	_ = json.Unmarshal(b, &res)
	if resp.StatusCode != http.StatusCreated {
		return fmt.Errorf("start: %s: %s", resp.Status, res.Error)
	}
	_, _ = fmt.Fprintf(c.App.Writer, "started %s\n", res.ID)
	return nil
}
