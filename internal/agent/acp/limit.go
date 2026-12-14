package acp

import (
	"errors"

	acpsdk "github.com/coder/acp-go-sdk"

	"orc/internal/core"
)

// LimitClassifier recognizes the limit error of one agent. It reads the
// structured data of the ACP error, never its message text.
type LimitClassifier interface {
	// ClassifyLimit returns the limit when err is the agent's usage or rate
	// limit error, nil otherwise. The caller sets Err.
	ClassifyLimit(err error) *core.RateLimitError
}

// builtinLimitClassifiers maps an agent name (the agents.<name> key of worker.yaml)
// to its adapter. Adding an agent is one adapter and one entry.
func builtinLimitClassifiers() map[string]LimitClassifier {
	return map[string]LimitClassifier{
		"claude":   claudeLimit{},
		"codex":    codexLimit{},
		"opencode": opencodeLimit{},
	}
}

// requestError returns the ACP request error in err's chain.
func requestError(err error) *acpsdk.RequestError {
	var re *acpsdk.RequestError
	if errors.As(err, &re) {
		return re
	}
	return nil
}
