package jira

import (
	"regexp"
	"strings"

	"orc/internal/core"
)

// issueKey is the shape of a Jira issue key: a project key (a letter,
// then letters, digits or underscores) and a positive number.
var issueKey = regexp.MustCompile(`^[A-Z][A-Z0-9_]*-[1-9][0-9]*$`)

// SubjectLinks links jira:KEY subjects to their issue page.
type SubjectLinks struct{ base string }

// NewSubjectLinks returns the subject links of the Jira at baseURL.
func NewSubjectLinks(baseURL string) SubjectLinks {
	return SubjectLinks{base: strings.TrimRight(baseURL, "/")}
}

// SubjectLink returns the link of a jira subject.
func (l SubjectLinks) SubjectLink(subject string) (core.Link, bool) {
	key, ok := strings.CutPrefix(subject, SourceName+":")
	if !ok || !issueKey.MatchString(key) {
		return core.Link{}, false
	}
	return core.Link{Label: key, URL: l.base + "/browse/" + key, System: SourceName, Kind: core.LinkKindIssue}, true
}
