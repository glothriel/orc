package acp

import (
	"encoding/json"

	"orc/internal/core"
)

// codexLimit: data {"codexErrorInfo":"usageLimitExceeded"}; no reset time.
// The shape is unconfirmed (no real sample).
type codexLimit struct{}

func (codexLimit) ClassifyLimit(err error) *core.RateLimitError {
	re := requestError(err)
	if re == nil {
		return nil
	}
	var d struct {
		CodexErrorInfo string `json:"codexErrorInfo"`
	}
	if json.Unmarshal(re.Data, &d) != nil || d.CodexErrorInfo != "usageLimitExceeded" {
		return nil
	}
	return &core.RateLimitError{}
}
