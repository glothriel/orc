// Package result implements the agent decision contract: the contract
// text appended to prompts (CP) and the result collector on the edge: the
// MCP server (streamable HTTP) with the submit_result tool, served to the
// agent's sandbox as the edge's orc service.
package result

import (
	_ "embed"
	"fmt"
	"strings"
	"text/template"
)

//go:embed contract.tmpl
var contractTemplate string

// Reminder is sent once in the same session when a turn ends without a
// valid submit_result.
const Reminder = "You ended your turn without calling submit_result. Call it now with your final result."

// Contract renders the contract text from contract.tmpl.
type Contract struct {
	tmpl *template.Template
}

// NewContract parses the embedded template.
func NewContract() (*Contract, error) {
	t, err := template.New("contract").Funcs(template.FuncMap{"join": strings.Join}).Parse(contractTemplate)
	if err != nil {
		return nil, fmt.Errorf("contract template: %w", err)
	}
	return &Contract{tmpl: t}, nil
}

// Render returns the contract text for the allowed verdicts.
func (c *Contract) Render(verdicts []string) (string, error) {
	var b strings.Builder
	if err := c.tmpl.Execute(&b, map[string]any{"Verdicts": verdicts}); err != nil {
		return "", fmt.Errorf("contract: %w", err)
	}
	return b.String(), nil
}
