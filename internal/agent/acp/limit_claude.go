package acp

import (
	"encoding/json"
	"time"

	"orc/internal/core"
)

// claudeLimit: data {"errorKind":"rate_limit","rateLimit":{"status":"rejected",
// "resetsAt":<unix seconds>,"rateLimitType":"five_hour"}}.
type claudeLimit struct{}

func (claudeLimit) ClassifyLimit(err error) *core.RateLimitError {
	re := requestError(err)
	if re == nil {
		return nil
	}
	var d struct {
		ErrorKind string `json:"errorKind"`
		RateLimit struct {
			Status        string `json:"status"`
			ResetsAt      int64  `json:"resetsAt"`
			RateLimitType string `json:"rateLimitType"`
		} `json:"rateLimit"`
	}
	if json.Unmarshal(re.Data, &d) != nil || d.ErrorKind != "rate_limit" || d.RateLimit.Status != "rejected" {
		return nil
	}
	rl := &core.RateLimitError{Type: d.RateLimit.RateLimitType}
	if d.RateLimit.ResetsAt > 0 {
		rl.ResetsAt = time.Unix(d.RateLimit.ResetsAt, 0).UTC()
	}
	return rl
}
