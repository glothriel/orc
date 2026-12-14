package acp

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	acpsdk "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/require"

	"orc/internal/core"
)

func reqErr(data string) error {
	return fmt.Errorf("wrapped: %w", &acpsdk.RequestError{Code: -32603, Message: "Internal error", Data: json.RawMessage(data)})
}

const claudeIssue = `{"errorKind":"rate_limit","rateLimit":{"status":"rejected","resetsAt":1796675400,"rateLimitType":"five_hour","overageStatus":"rejected","isUsingOverage":false,"unifiedWindows":{"five_hour":{"utilization":1,"resetsAt":1796675400,"status":"rejected"}}}}`

// The codex and opencode fixtures are unconfirmed: no real samples.
func TestClassifyLimit(t *testing.T) {
	future := time.Now().Add(time.Hour).Unix()
	tests := []struct {
		name, agent, data string
		match             bool
		resets            time.Time
		typ               string
	}{
		{"claude issue", "claude", claudeIssue, true, time.Unix(1796675400, 0), "five_hour"},
		{"claude allowed", "claude", `{"errorKind":"rate_limit","rateLimit":{"status":"allowed"}}`, false, time.Time{}, ""},
		{"claude other kind", "claude", `{"errorKind":"other"}`, false, time.Time{}, ""},
		{"unknown agent", "mine", claudeIssue, false, time.Time{}, ""},
		{"no data", "claude", ``, false, time.Time{}, ""},
		{"codex", "codex", `{"codexErrorInfo":"usageLimitExceeded"}`, true, time.Time{}, ""},
		{"codex other", "codex", `{"codexErrorInfo":"badRequest"}`, false, time.Time{}, ""},
		{"opencode ms epoch", "opencode", fmt.Sprintf(`{"errorName":"APIError","statusCode":429,"responseHeaders":{"x-ratelimit-reset":"%d"}}`, future*1000), true, time.Unix(future, 0), ""},
		{"opencode http date", "opencode", `{"errorName":"APIError","statusCode":429,"responseHeaders":{"Retry-After":"Wed, 21 Oct 2026 07:28:00 GMT"}}`, true, time.Date(2026, 10, 21, 7, 28, 0, 0, time.UTC), ""},
		{"opencode text", "opencode", `{"errorName":"APIError","message":"Usage limit reached"}`, true, time.Time{}, ""},
		{"opencode 500", "opencode", `{"errorName":"APIError","statusCode":500}`, false, time.Time{}, ""},
		{"opencode other name", "opencode", `{"errorName":"Other","statusCode":429}`, false, time.Time{}, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := builtinLimitClassifiers()[tc.agent]
			if c == nil {
				require.False(t, tc.match)
				return
			}
			rl := c.ClassifyLimit(reqErr(tc.data))
			if !tc.match {
				require.Nil(t, rl)
				return
			}
			require.NotNil(t, rl)
			require.True(t, tc.resets.Equal(rl.ResetsAt), "%v != %v", tc.resets, rl.ResetsAt)
			require.Equal(t, tc.typ, rl.Type)
		})
	}
	require.Equal(t, int64(1796675400), builtinLimitClassifiers()["claude"].ClassifyLimit(reqErr(claudeIssue)).ResetsAt.Unix())
	require.Nil(t, builtinLimitClassifiers()["claude"].ClassifyLimit(errors.New("plain")))
}

func TestOpencodeRetryAfterSeconds(t *testing.T) {
	rl := opencodeLimit{}.ClassifyLimit(reqErr(`{"errorName":"APIError","statusCode":429,"responseHeaders":{"retry-after":"120"}}`))
	require.NotNil(t, rl)
	require.WithinDuration(t, time.Now().Add(2*time.Minute), rl.ResetsAt, 5*time.Second)
}

func TestSessionPromptWrapsLimit(t *testing.T) {
	var rl *core.RateLimitError
	err := fmt.Errorf("acp session/prompt: %w", func() error {
		e := claudeLimit{}.ClassifyLimit(reqErr(claudeIssue))
		e.Err = reqErr(claudeIssue)
		return e
	}())
	require.ErrorAs(t, err, &rl)
	require.Equal(t, "five_hour", rl.Type)
	var re *acpsdk.RequestError
	require.ErrorAs(t, err, &re)
}
