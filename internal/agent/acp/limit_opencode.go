package acp

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"orc/internal/core"
)

// opencodeLimit: data {"errorName":"APIError","statusCode":429,"message":...,
// "responseHeaders":{"retry-after":...,"x-ratelimit-reset":...}}. The shape is
// unconfirmed (no real sample).
type opencodeLimit struct{}

func (opencodeLimit) ClassifyLimit(err error) *core.RateLimitError {
	re := requestError(err)
	if re == nil {
		return nil
	}
	var d struct {
		ErrorName  string            `json:"errorName"`
		StatusCode int               `json:"statusCode"`
		Message    string            `json:"message"`
		Headers    map[string]string `json:"responseHeaders"`
	}
	if json.Unmarshal(re.Data, &d) != nil || d.ErrorName != "APIError" {
		return nil
	}
	msg := strings.ToLower(d.Message)
	if d.StatusCode != 429 && !strings.Contains(msg, "rate limit") && !strings.Contains(msg, "usage limit") {
		return nil
	}
	rl := &core.RateLimitError{}
	h := map[string]string{}
	for k, v := range d.Headers {
		h[strings.ToLower(k)] = strings.TrimSpace(v)
	}
	if v := h["retry-after"]; v != "" {
		if secs, err := strconv.ParseInt(v, 10, 64); err == nil && secs >= 0 {
			rl.ResetsAt = time.Now().Add(time.Duration(secs) * time.Second).UTC()
		} else if t, err := time.Parse(time.RFC1123, v); err == nil {
			rl.ResetsAt = t.UTC()
		}
	}
	if rl.ResetsAt.IsZero() {
		if ms, err := strconv.ParseInt(h["x-ratelimit-reset"], 10, 64); err == nil && ms > 0 {
			rl.ResetsAt = time.UnixMilli(ms).UTC()
		}
	}
	return rl
}
