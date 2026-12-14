package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/urfave/cli/v2"

	"orc/internal/secret"
)

// apiFlags are the flags of the commands that go through the control
// plane API (apiPost).
func apiFlags() []cli.Flag {
	return []cli.Flag{
		&cli.StringFlag{Name: "url", Value: "http://localhost:8080", Usage: "control plane HTTP address"},
		&cli.StringFlag{Name: "username", Value: "admin"},
		&cli.StringFlag{Name: "password", Value: "env:ORC_UI_PASSWORD", Usage: "env: ref of the password"},
	}
}

// apiPost posts a JSON body (nil: none) to the control plane API and
// decodes the answer into out; a status other than want is an error with
// the API's message.
func apiPost(c *cli.Context, path string, body any, want int, out any) error {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("encode request: %w", err)
		}
		r = bytes.NewReader(b)
	}
	pw, err := cliPassword(c.String("password"))
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(c.Context, http.MethodPost, strings.TrimRight(c.String("url"), "/")+path, r)
	if err != nil {
		return fmt.Errorf("request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.SetBasicAuth(c.String("username"), pw)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("%w", err) // a *url.Error names the method and URL
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != want {
		var res struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(b, &res)
		return fmt.Errorf("%s: %s", resp.Status, res.Error)
	}
	if err := json.Unmarshal(b, out); err != nil {
		return fmt.Errorf("decode answer: %w", err)
	}
	return nil
}

func startCommand() *cli.Command {
	return &cli.Command{
		Name:      "start",
		Usage:     "start a workflow run through the control plane API (POST /api/workflow-runs)",
		ArgsUsage: "<workflow>",
		Flags: append([]cli.Flag{
			&cli.StringFlag{Name: "subject"},
			&cli.StringSliceFlag{Name: "input", Usage: "k=v (v as JSON when valid)"},
		}, apiFlags()...),
		Action: startAction,
	}
}

func startAction(c *cli.Context) error {
	if c.NArg() != 1 {
		return fmt.Errorf("start: expected one <workflow> argument, got %d", c.NArg())
	}
	input, err := parseInput(c.StringSlice("input"))
	if err != nil {
		return err
	}
	var res struct {
		ID string `json:"id"`
	}
	body := map[string]any{"workflow": c.Args().First(), "subject": c.String("subject"), "input": input}
	if err := apiPost(c, "/api/workflow-runs", body, http.StatusCreated, &res); err != nil {
		return fmt.Errorf("start: %w", err)
	}
	_, _ = fmt.Fprintf(c.App.Writer, "started %s\n", res.ID)
	return nil
}

// stopCommand is orc terminate and orc interrupt: POST
// /api/workflow-runs/{id}/<name>, printing the workflow run's status.
func stopCommand(name, usage string) *cli.Command {
	return &cli.Command{
		Name:      name,
		Usage:     usage + " through the control plane API (POST /api/workflow-runs/{id}/" + name + ")",
		ArgsUsage: "<workflow-run-id>",
		Flags:     apiFlags(),
		Action: func(c *cli.Context) error {
			if c.NArg() != 1 {
				return fmt.Errorf("%s: expected one <workflow-run-id> argument, got %d", name, c.NArg())
			}
			var res struct {
				ID     string `json:"id"`
				Status string `json:"status"`
			}
			if err := apiPost(c, "/api/workflow-runs/"+url.PathEscape(c.Args().First())+"/"+name, nil, http.StatusOK, &res); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
			_, _ = fmt.Fprintf(c.App.Writer, "%s %s\n", res.Status, res.ID)
			return nil
		},
	}
}

// cliPassword reads the variable the env: ref names; the CLI has no stores.
func cliPassword(ref string) (string, error) {
	name, err := secret.ParseEnv(ref)
	if err != nil {
		return "", fmt.Errorf("--password: %w", err)
	}
	v := os.Getenv(name)
	if v == "" {
		return "", fmt.Errorf("--password %s: environment variable %s is not set", ref, name)
	}
	return v, nil
}
