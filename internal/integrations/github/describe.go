package github

import (
	"fmt"
	"strings"

	"orc/internal/core"
)

// EventDescriptions describes the github.pr_* and github.issue_* event filters.
type EventDescriptions struct{}

// eventWhat is the words for an event type of the plugin; ok is false for
// others.
func eventWhat(typ string) (string, bool) {
	switch typ {
	case EventReviewSubmitted:
		return "a review", true
	case EventCommentAdded, EventIssueCommentAdded:
		return "a comment", true
	case EventMerged:
		return "a merge", true
	case EventClosed, EventIssueClosed:
		return "a close", true
	case EventLabelAdded, EventLabelRemoved, EventIssueLabelAdded, EventIssueLabelRemoved:
		return "a label", true
	case EventCIFailed:
		return "a failed CI", true
	case EventCIPassed:
		return "a passed CI", true
	case EventConflicted:
		return "a merge conflict", true
	case EventWorkflowRunCompleted:
		return "a completed GitHub workflow run", true
	}
	return "", false
}

// DescribeEvent describes a filter of a github event type. The target is
// the pr or issue ref of the filter's match (org/repo#N), empty without one.
func (EventDescriptions) DescribeEvent(f core.EventFilter) (core.EventDescription, bool) {
	what, ok := eventWhat(f.Type)
	if !ok {
		return core.EventDescription{}, false
	}
	d := core.EventDescription{What: what}
	key, kind, path := "pr", core.LinkKindPullRequest, "pull"
	if strings.HasPrefix(f.Type, "github.issue_") {
		key, kind, path = "issue", core.LinkKindIssue, "issues"
	}
	ref, _ := f.Match[key].(string)
	repo, num, found := strings.Cut(ref, "#")
	if found && strings.Count(repo, "/") == 1 && num != "" {
		d.Target = ref
		d.Link = &core.Link{Label: ref, URL: fmt.Sprintf("https://github.com/%s/%s/%s", repo, path, num), System: SourceName, Kind: kind}
	}
	return d, true
}
