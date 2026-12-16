package github

import (
	"context"
	"fmt"
	"time"

	"orc/internal/core"
)

// Event types of pull requests.
const (
	EventReviewSubmitted = "github.pr_review_submitted"
	EventCommentAdded    = "github.pr_comment_added"
	EventMerged          = "github.pr_merged"
	EventClosed          = "github.pr_closed"
	EventLabelAdded      = "github.pr_label_added"
	EventLabelRemoved    = "github.pr_label_removed"
	EventCIFailed        = "github.pr_ci_failed"
	EventCIPassed        = "github.pr_ci_passed"
	EventConflicted      = "github.pr_conflicted"
)

// Event types of issues.
const (
	EventIssueLabelAdded   = "github.issue_label_added"
	EventIssueLabelRemoved = "github.issue_label_removed"
	EventIssueCommentAdded = "github.issue_comment_added"
	EventIssueClosed       = "github.issue_closed"
)

// Event type of GitHub workflow runs.
const EventWorkflowRunCompleted = "github.workflow_run_completed"

// Differ computes pull request and issue events from two snapshots. On
// the first read labels are compared with the empty set, reviews, comments
// and the state are a baseline without events, and CI is one unless the
// head of an open pull request failed (a snapshot stored before CI was
// recorded is a baseline).
type Differ struct {
	botLogin string
	lookup   func(ctx context.Context) (string, error)
}

// NewDiffer returns the differ; botLogin marks the actor as a bot.
func NewDiffer(botLogin string) *Differ { return &Differ{botLogin: botLogin} }

// NewLookupDiffer returns the differ whose bot login comes from lookup, read
// at each Diff; a failed lookup fails the Diff.
func NewLookupDiffer(lookup func(ctx context.Context) (string, error)) *Differ {
	return &Differ{lookup: lookup}
}

// withLogin returns the differ with the bot login looked up.
func (d *Differ) withLogin() (*Differ, error) {
	if d.lookup == nil {
		return d, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), appLookupTimeout)
	defer cancel()
	login, err := d.lookup(ctx)
	if err != nil {
		return nil, fmt.Errorf("github bot login: %w", err)
	}
	return &Differ{botLogin: login}, nil
}

// Diff returns the events between prev (nil on the first read) and cur.
func (d *Differ) Diff(prev *core.EntitySnapshot, cur core.EntitySnapshot) ([]core.Event, error) {
	d, err := d.withLogin()
	if err != nil {
		return nil, err
	}
	switch cur.Ref.Kind {
	case KindIssue:
		return d.diffIssue(prev, cur)
	case KindRun:
		return diffRun(prev, cur)
	}
	c, err := fromMap[prState](cur.Data)
	if err != nil {
		return nil, err
	}
	var p prState
	if prev != nil {
		if p, err = fromMap[prState](prev.Data); err != nil {
			return nil, err
		}
	}
	pr := fmt.Sprintf("%s#%d", c.Repo, c.Number)
	subject := "github:" + pr
	taken := cur.TakenAt.UTC().Format(time.RFC3339Nano)
	newEvent := func(typ, id string, a actor, extra map[string]any) core.Event {
		data := map[string]any{"repo": c.Repo, "number": c.Number, "pr": pr}
		for k, v := range extra {
			data[k] = v
		}
		return core.Event{Type: typ, Subject: subject, Data: data, At: cur.TakenAt,
			Actor:     d.actor(a),
			DedupeKey: fmt.Sprintf("%s:%s:%s", subject, typ, id)}
	}
	var out []core.Event
	for _, l := range newLabels(p.Labels, c.Labels) {
		out = append(out, newEvent(EventLabelAdded, l+"@"+taken, c.LabeledBy[l], map[string]any{"label": l}))
	}
	if prev != nil {
		for _, l := range newLabels(c.Labels, p.Labels) {
			out = append(out, newEvent(EventLabelRemoved, l+"@"+taken, c.UnlabeledBy[l], map[string]any{"label": l}))
		}
	}
	// Conflicts: dirty on the first read or turned dirty from a known state;
	// unknown is never the event itself; the dedupe key keeps dirty, unknown, dirty on one commit to one event. The dedupe key
	// is the head SHA: one event per commit.
	if c.State == "open" && c.MergeableState == "dirty" && c.HeadSHA != "" && (prev == nil || p.MergeableState != "dirty") {
		out = append(out, newEvent(EventConflicted, c.HeadSHA, actor{Bot: true}, map[string]any{"sha": c.HeadSHA}))
	}
	if prev == nil {
		// CI that failed before the first read is an event, keyed by the
		// head SHA alone: a first read has no earlier read to tell it from.
		if c.State == "open" && c.CI.State == ciFailure && c.CI.SHA != "" {
			_, extra, _ := ciEvent(ci{State: ciSuccess}, c.CI)
			out = append(out, newEvent(EventCIFailed, c.CI.SHA, actor{Bot: true}, extra))
		}
		return out, nil
	}
	seen := map[int64]bool{}
	for _, r := range p.Reviews {
		if r.State != "PENDING" {
			seen[r.ID] = true
		}
	}
	for _, r := range c.Reviews {
		if r.State == "PENDING" || seen[r.ID] {
			continue
		}
		comments := make([]any, 0, len(r.Comments))
		for _, rc := range r.Comments {
			comments = append(comments, map[string]any{"comment_id": rc.ID, "in_reply_to_id": rc.InReplyTo, "path": rc.Path, "line": rc.Line, "body": rc.Body})
		}
		out = append(out, newEvent(EventReviewSubmitted, fmt.Sprint(r.ID), r.author(),
			map[string]any{"review_id": r.ID, "state": r.State, "body": r.Body, "comments": comments}))
	}
	known := map[int64]bool{}
	for _, cm := range p.Comments {
		known[cm.ID] = true
	}
	for _, cm := range c.Comments {
		if !known[cm.ID] {
			out = append(out, newEvent(EventCommentAdded, fmt.Sprint(cm.ID), cm.author(), map[string]any{"comment_id": cm.ID, "body": cm.Body}))
		}
	}
	switch {
	case !p.Merged && c.Merged:
		out = append(out, newEvent(EventMerged, "merged@"+taken, c.MergedBy, nil))
	case p.State != "closed" && c.State == "closed" && !c.Merged:
		out = append(out, newEvent(EventClosed, "closed@"+taken, actor{}, nil))
	}
	if typ, extra, ok := ciEvent(p.CI, c.CI); ok {
		out = append(out, newEvent(typ, c.CI.SHA+"@"+taken, actor{Bot: true}, extra))
	}
	return out, nil
}

// ciEvent returns github.pr_ci_failed or github.pr_ci_passed with its data when cur
// reached failure or success on a new commit or from another state; prev
// without a state (not recorded) is a baseline. CI is not a person, so
// its events come from a bot.
func ciEvent(prev, cur ci) (string, map[string]any, bool) {
	if prev.State == "" || (prev.State == cur.State && prev.SHA == cur.SHA) {
		return "", nil, false
	}
	switch cur.State {
	case ciFailure:
		failed := make([]any, 0, len(cur.Failed))
		for _, r := range cur.Failed {
			failed = append(failed, map[string]any{"workflow": r.Workflow, "conclusion": r.Conclusion, "url": r.URL})
		}
		return EventCIFailed, map[string]any{"sha": cur.SHA, "failed": failed}, true
	case ciSuccess:
		return EventCIPassed, map[string]any{"sha": cur.SHA}, true
	}
	return "", nil, false
}

func (d *Differ) actor(a actor) core.Actor {
	return core.Actor{Login: a.Login, Bot: a.Bot || isBot(a.Login, d.botLogin), Untrusted: a.Untrusted}
}

// author is the comment's author; a comment written by orc counts as a
// bot even when orc posts with a person's account.
func (c comment) author() actor {
	a := c.Author
	a.Bot = a.Bot || c.Orc
	return a
}

// author is the review's author; a review written by orc counts as a bot
// even when orc posts with a person's account.
func (r rev) author() actor {
	a := r.Author
	a.Bot = a.Bot || r.Orc
	return a
}

// newLabels returns the labels of cur missing in prev.
func newLabels(prev, cur []string) []string {
	had := map[string]bool{}
	for _, l := range prev {
		had[l] = true
	}
	var out []string
	for _, l := range cur {
		if !had[l] {
			out = append(out, l)
		}
	}
	return out
}

// diffIssue computes github.issue_label_added, github.issue_label_removed, github.issue_comment_added and github.issue_closed; every
// event's data carries the issue title and its body as description.
func (d *Differ) diffIssue(prev *core.EntitySnapshot, cur core.EntitySnapshot) ([]core.Event, error) {
	c, err := fromMap[issueState](cur.Data)
	if err != nil {
		return nil, err
	}
	var p issueState
	if prev != nil {
		if p, err = fromMap[issueState](prev.Data); err != nil {
			return nil, err
		}
	}
	ref := fmt.Sprintf("%s#%d", c.Repo, c.Number)
	subject := "github:" + ref
	taken := cur.TakenAt.UTC().Format(time.RFC3339Nano)
	newEvent := func(typ, id string, a actor, extra map[string]any) core.Event {
		data := map[string]any{"repo": c.Repo, "number": c.Number, "issue": ref, "title": c.Title, "description": c.Body}
		for k, v := range extra {
			data[k] = v
		}
		return core.Event{Type: typ, Subject: subject, Data: data, At: cur.TakenAt, Actor: d.actor(a),
			DedupeKey: fmt.Sprintf("%s:%s:%s", subject, typ, id)}
	}
	var out []core.Event
	for _, l := range newLabels(p.Labels, c.Labels) {
		out = append(out, newEvent(EventIssueLabelAdded, l+"@"+taken, c.LabeledBy[l], map[string]any{"label": l}))
	}
	if prev == nil {
		return out, nil
	}
	for _, l := range newLabels(c.Labels, p.Labels) {
		out = append(out, newEvent(EventIssueLabelRemoved, l+"@"+taken, c.UnlabeledBy[l], map[string]any{"label": l}))
	}
	known := map[int64]bool{}
	for _, cm := range p.Comments {
		known[cm.ID] = true
	}
	for _, cm := range c.Comments {
		if !known[cm.ID] {
			out = append(out, newEvent(EventIssueCommentAdded, fmt.Sprint(cm.ID), cm.author(), map[string]any{"comment_id": cm.ID, "body": cm.Body}))
		}
	}
	if p.State != "closed" && c.State == "closed" {
		closer := c.ClosedBy
		if closer.Login == "" {
			// GitHub named no closer: a bot, so author: humans never matches.
			closer = actor{Bot: true}
		}
		out = append(out, newEvent(EventIssueClosed, "closed@"+taken, closer, nil))
	}
	return out, nil
}

// eventTypes are the event types the differ emits.
func eventTypes() []string {
	return []string{
		EventReviewSubmitted, EventCommentAdded, EventMerged, EventClosed,
		EventLabelAdded, EventLabelRemoved, EventCIFailed, EventCIPassed, EventConflicted,
		EventIssueLabelAdded, EventIssueLabelRemoved, EventIssueCommentAdded, EventIssueClosed,
		EventWorkflowRunCompleted,
	}
}

// diffRun emits github.workflow_run_completed when the attempt is completed
// and prev is missing, incomplete or of another attempt; the first read is
// not a baseline.
func diffRun(prev *core.EntitySnapshot, cur core.EntitySnapshot) ([]core.Event, error) {
	c, err := fromMap[runState](cur.Data)
	if err != nil {
		return nil, err
	}
	if c.Status != "completed" {
		return nil, nil
	}
	if prev != nil {
		p, err := fromMap[runState](prev.Data)
		if err != nil {
			return nil, err
		}
		if p.Status == "completed" && p.RunAttempt == c.RunAttempt {
			return nil, nil
		}
	}
	return []core.Event{{
		Type:    EventWorkflowRunCompleted,
		Subject: "github:" + runRefID(c.Repo, c.RunID),
		Actor:   core.Actor{Bot: true},
		At:      cur.TakenAt,
		Data: map[string]any{"repo": c.Repo, "run_id": c.RunID, "run_attempt": c.RunAttempt, "url": c.URL,
			"workflow": c.Workflow, "ref": c.Ref, "head_sha": c.HeadSHA, "conclusion": c.Conclusion},
		DedupeKey: fmt.Sprintf("%s/%d/%d", c.Repo, c.RunID, c.RunAttempt),
	}}, nil
}
