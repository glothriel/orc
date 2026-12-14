package slack

import (
	"net/url"
	"strings"

	"orc/internal/core"
)

// SubjectLinks links slack:<channel>:<thread ts> subjects to their thread.
type SubjectLinks struct{}

// NewSubjectLinks returns the subject links of Slack.
func NewSubjectLinks() SubjectLinks { return SubjectLinks{} }

// SubjectLink returns the link of a slack subject.
func (SubjectLinks) SubjectLink(subject string) (core.Link, bool) {
	rest, ok := strings.CutPrefix(subject, SourceName+":")
	if !ok {
		return core.Link{}, false
	}
	channel, ts, ok := strings.Cut(rest, ":")
	if !ok || channel == "" || ts == "" || strings.ContainsAny(rest[len(channel)+1:], ":/ ") {
		return core.Link{}, false
	}
	return core.Link{Label: "Slack thread", System: SourceName, Kind: core.LinkKindThread,
		URL: "https://slack.com/app_redirect?channel=" + url.QueryEscape(channel) + "&message_ts=" + url.QueryEscape(ts)}, true
}
