package github

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"orc/internal/core"
)

// cursorLag is subtracted from the poll time to tolerate clock skew and
// search index lag.
const cursorLag = 2 * time.Minute

// prState is the snapshot of a pull request (EntitySnapshot.Data).
type prState struct {
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	State  string `json:"state"`
	Merged bool   `json:"merged"`
	// HeadSHA and MergeableState ("dirty" = conflicts; "unknown" when null).
	HeadSHA        string   `json:"head_sha"`
	MergeableState string   `json:"mergeable_state"`
	MergedBy       actor    `json:"merged_by"`
	Labels         []string `json:"labels"`
	// LabeledBy is who added each label last (labelActors).
	LabeledBy map[string]actor `json:"labeled_by,omitempty"`
	Reviews   []rev            `json:"reviews"`
	Comments  []comment        `json:"comments"`
	CI        ci               `json:"ci"`
}

type actor struct {
	Login string `json:"login"`
	Bot   bool   `json:"bot"`
	// Untrusted is set on a human without enough repository permission.
	Untrusted bool `json:"untrusted,omitempty"`
}

type rev struct {
	ID       int64        `json:"id"`
	State    string       `json:"state"`
	Body     string       `json:"body"`
	Author   actor        `json:"author"`
	Comments []revComment `json:"comments"`
	// Orc is set when the review was written by orc: it has comments, all
	// carry an orc marker, and its body is empty or carries one.
	Orc bool `json:"orc,omitempty"`
}

type revComment struct {
	ID        int64  `json:"id"`
	InReplyTo int64  `json:"in_reply_to_id"`
	Path      string `json:"path"`
	Line      int    `json:"line"`
	Body      string `json:"body"`
}

// comment is an issue or pull request comment; Orc is set when its body
// carries an orc marker (written by orc, whatever the account).
type comment struct {
	ID     int64  `json:"id"`
	Body   string `json:"body"`
	Author actor  `json:"author"`
	Orc    bool   `json:"orc,omitempty"`
}

func (s *Source) toComment(ctx context.Context, repo string, c issueComment) comment {
	cm := comment{ID: c.ID, Body: c.Body, Orc: hasMarkerTag(c.Body)}
	// A comment written by orc is a bot's whatever the account; no lookup.
	if cm.Orc {
		cm.Author = toActor(&c.User)
	} else {
		cm.Author = s.actorOf(ctx, repo, &c.User)
	}
	return cm
}

func toActor(u *user) actor {
	if u == nil {
		return actor{}
	}
	return actor{Login: u.Login, Bot: u.Type == "Bot"}
}

// actorOf is toActor with the trust of a human resolved in repo.
func (s *Source) actorOf(ctx context.Context, repo string, u *user) actor {
	a := toActor(u)
	if u != nil && !a.Bot && a.Login != "" && !isBot(a.Login, s.botLogin(ctx)) {
		a.Untrusted = !s.trust.trusted(ctx, repo, a.Login)
	}
	return a
}

// Source is the GitHub core.Source of pull requests and issues in the
// configured repositories.
type Source struct {
	c     *Client
	cfg   Config
	clock core.Clock
	trust *trust

	// tracked holds the run refs of the last Subscribed call (guarded by mu).
	mu      sync.Mutex
	tracked map[string]bool
}

// botLogin is the bot's login, from the lookup when configured; a failed
// lookup gives an empty login (the actor is then checked for trust).
func (s *Source) botLogin(ctx context.Context) string {
	if s.cfg.BotLookup == nil {
		return s.cfg.BotLogin
	}
	login, err := s.cfg.BotLookup(ctx)
	if err != nil {
		return ""
	}
	return login
}

// webhookSecret reads the secret for one webhook request.
func (s *Source) webhookSecret(ctx context.Context) ([]byte, error) {
	if s.cfg.WebhookSecretFunc == nil {
		return []byte(s.cfg.WebhookSecret), nil
	}
	v, err := s.cfg.WebhookSecretFunc(ctx)
	if err != nil {
		return nil, fmt.Errorf("github webhook secret: %w", err)
	}
	return []byte(v), nil
}

// NewSource returns the source.
func NewSource(c *Client, cfg Config, clock core.Clock) *Source {
	return &Source{c: c, cfg: cfg, clock: clock, trust: newTrust(c, clock, cfg.Trusted)}
}

// Changed searches pull requests and issues updated since the cursor in
// every configured repository (one search per organization for org/*) and
// adds the open pull requests whose workflow runs changed since the
// cursor (ciChanged) and those that are or may be conflicted with their
// base (conflictChanged), each once; the next cursor is the time of this pass
// minus 2 minutes (a zero cursor starts 2 minutes back).
func (s *Source) Changed(ctx context.Context, since core.PollCursor) ([]core.EntityRef, core.PollCursor, error) {
	now := s.clock.Now()
	from := since.At
	if from.IsZero() {
		from = now.Add(-cursorLag)
	}
	var refs []core.EntityRef
	for _, scope := range searchScopes(s.cfg.Repos) {
		for _, kind := range []struct {
			q   string
			ref func(string, int) core.EntityRef
		}{{"is:pr", prRef}, {"is:issue", issueRef}} {
			found, err := s.search(ctx, fmt.Sprintf("%s %s updated:>=%s", kind.q, scope, from.UTC().Format(time.RFC3339)))
			if err != nil {
				return nil, since, err
			}
			for _, f := range found {
				if core.MatchAnyRepo(s.cfg.Repos, f.repo) {
					refs = append(refs, kind.ref(f.repo, f.number))
				}
			}
		}
	}
	open, err := s.openPRs(ctx)
	if err != nil {
		return nil, since, err
	}
	ciRefs, err := s.ciChanged(ctx, open, from)
	if err != nil {
		return nil, since, err
	}
	for _, ref := range ciRefs {
		if !slices.Contains(refs, ref) {
			refs = append(refs, ref)
		}
	}
	conflictRefs, err := s.conflictChanged(ctx, open)
	if err != nil {
		return nil, since, err
	}
	for _, ref := range conflictRefs {
		if !slices.Contains(refs, ref) {
			refs = append(refs, ref)
		}
	}
	return refs, core.PollCursor{Name: since.Name, At: now.Add(-cursorLag)}, nil
}

// searchScopes turns repository patterns into search qualifiers: org:X
// for X/*, repo:X/Y otherwise (repositories of a listed organization are
// covered by its qualifier).
func searchScopes(patterns []string) []string {
	var orgs, scopes []string
	for _, p := range patterns {
		if org, ok := strings.CutSuffix(p, "/*"); ok {
			orgs = append(orgs, org)
			scopes = append(scopes, "org:"+org)
		}
	}
	for _, p := range patterns {
		if strings.HasSuffix(p, "/*") || core.MatchAnyRepo(orgPatterns(orgs), p) {
			continue
		}
		scopes = append(scopes, "repo:"+p)
	}
	return scopes
}

func orgPatterns(orgs []string) []string {
	out := make([]string, len(orgs))
	for i, o := range orgs {
		out[i] = o + "/*"
	}
	return out
}

type found struct {
	repo   string
	number int
}

// search returns the repository and number of every item on every page
// of an issue search.
func (s *Source) search(ctx context.Context, q string) ([]found, error) {
	var out []found
	for page := 1; ; page++ {
		var res struct {
			Items []struct {
				Number        int    `json:"number"`
				RepositoryURL string `json:"repository_url"`
			} `json:"items"`
		}
		path := fmt.Sprintf("/search/issues?q=%s&per_page=100&page=%d", url.QueryEscape(q), page)
		if err := s.c.do(ctx, http.MethodGet, path, nil, &res); err != nil {
			return nil, err
		}
		for _, it := range res.Items {
			_, repo, ok := strings.Cut(it.RepositoryURL, "/repos/")
			if !ok || strings.Count(repo, "/") != 1 {
				return nil, fmt.Errorf("github search: unexpected repository_url %q", it.RepositoryURL)
			}
			out = append(out, found{repo: repo, number: it.Number})
		}
		if len(res.Items) < 100 {
			return out, nil
		}
	}
}

// Entity kinds of the source.
const (
	KindPR    = "pr"
	KindIssue = "issue"
	KindRun   = "run"
)

// Subscribed returns the pull requests that github.pr_* filters of the
// subscriptions name with a string pr match "owner/repo#N", in a repository of
// the configuration, each once, in order of first appearance.
func (s *Source) Subscribed(subs []core.Subscription) []core.EntityRef {
	var refs []core.EntityRef
	seen := map[string]bool{}
	runs := map[string]bool{}
	for _, sub := range subs {
		for _, f := range sub.Events {
			if f.Type == EventWorkflowRunCompleted {
				if id, ok := s.runID(f.Match); ok && !runs[id] {
					runs[id] = true
					refs = append(refs, core.EntityRef{Source: SourceName, Kind: KindRun, ID: id})
				}
				continue
			}
			if !strings.HasPrefix(f.Type, "github.pr_") {
				continue
			}
			pr, ok := f.Match["pr"].(string)
			if !ok || seen[pr] {
				continue
			}
			repo, num, ok := strings.Cut(pr, "#")
			if !ok || !core.MatchAnyRepo(s.cfg.Repos, repo) {
				continue
			}
			if n, err := strconv.Atoi(num); err != nil || n <= 0 {
				continue
			}
			seen[pr] = true
			refs = append(refs, core.EntityRef{Source: SourceName, Kind: KindPR, ID: pr})
		}
	}
	s.mu.Lock()
	s.tracked = runs
	s.mu.Unlock()
	return refs
}

// runID returns the run ref ID of a match with a repo in the configuration and
// a run_id (a number or a numeric string).
func (s *Source) runID(match map[string]any) (string, bool) {
	repo, ok := match["repo"].(string)
	if !ok || !core.MatchAnyRepo(s.cfg.Repos, repo) || strings.Count(repo, "/") != 1 {
		return "", false
	}
	var id int64
	switch v := match["run_id"].(type) {
	case float64:
		id = int64(v)
		if float64(id) != v {
			return "", false
		}
	case int:
		id = int64(v)
	case int64:
		id = v
	case json.Number:
		n, err := v.Int64()
		if err != nil {
			return "", false
		}
		id = n
	case string:
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return "", false
		}
		id = n
	}
	if id <= 0 {
		return "", false
	}
	return runRefID(repo, id), true
}

func runRefID(repo string, id int64) string { return fmt.Sprintf("%s/actions/runs/%d", repo, id) }

func (s *Source) isTracked(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tracked[id]
}

func prRef(repo string, n int) core.EntityRef {
	return core.EntityRef{Source: SourceName, Kind: KindPR, ID: fmt.Sprintf("%s#%d", repo, n)}
}

func issueRef(repo string, n int) core.EntityRef {
	return core.EntityRef{Source: SourceName, Kind: KindIssue, ID: fmt.Sprintf("%s#%d", repo, n)}
}

// Webhook verifies X-Hub-Signature-256 and returns the pull request of a
// pull_request, pull_request_review, pull_request_review_comment or
// issue_comment (on a pull request) delivery, the issue of an issues or
// issue_comment (on an issue) delivery, or the pull requests of the run
// of a workflow_run delivery (mapped as by the poller, runPRs), in a
// configured repository.
func (s *Source) Webhook(ctx context.Context, headers map[string][]string, body []byte) ([]core.EntityRef, error) {
	h := http.Header(headers)
	sig, ok := strings.CutPrefix(h.Get("X-Hub-Signature-256"), "sha256=")
	got, err := hex.DecodeString(sig)
	secret, serr := s.webhookSecret(ctx)
	if serr != nil {
		return nil, serr
	}
	if len(secret) == 0 || !ok || err != nil {
		return nil, fmt.Errorf("github webhook signature: %w", core.ErrUnauthorized)
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	if !hmac.Equal(got, mac.Sum(nil)) {
		return nil, fmt.Errorf("github webhook signature: %w", core.ErrUnauthorized)
	}
	var p struct {
		Action     string `json:"action"`
		Repository struct {
			FullName string `json:"full_name"`
		} `json:"repository"`
		PullRequest *struct {
			Number int `json:"number"`
		} `json:"pull_request"`
		Issue *struct {
			Number      int             `json:"number"`
			PullRequest json.RawMessage `json:"pull_request"`
		} `json:"issue"`
		WorkflowRun *workflowRun `json:"workflow_run"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return nil, fmt.Errorf("github webhook: %w", err)
	}
	if !core.MatchAnyRepo(s.cfg.Repos, p.Repository.FullName) {
		return nil, nil
	}
	switch h.Get("X-GitHub-Event") {
	case "pull_request", "pull_request_review", "pull_request_review_comment":
		if p.PullRequest != nil {
			return []core.EntityRef{prRef(p.Repository.FullName, p.PullRequest.Number)}, nil
		}
	case "issue_comment", "issues":
		switch {
		case p.Issue == nil:
		case len(p.Issue.PullRequest) > 0 && string(p.Issue.PullRequest) != "null":
			return []core.EntityRef{prRef(p.Repository.FullName, p.Issue.Number)}, nil
		default:
			return []core.EntityRef{issueRef(p.Repository.FullName, p.Issue.Number)}, nil
		}
	case "workflow_run":
		if p.WorkflowRun == nil {
			return nil, nil
		}
		// Without the poller's open set every mapped pull request is
		// returned; a closed one whose CI did not change diffs to nothing.
		numbers, err := runPRs(ctx, s.c, p.Repository.FullName, []workflowRun{*p.WorkflowRun})
		if err != nil {
			return nil, err
		}
		var refs []core.EntityRef
		for _, n := range numbers {
			refs = append(refs, prRef(p.Repository.FullName, n))
		}
		if id := runRefID(p.Repository.FullName, p.WorkflowRun.ID); p.Action == "completed" && s.isTracked(id) {
			refs = append(refs, core.EntityRef{Source: SourceName, Kind: KindRun, ID: id})
		}
		return refs, nil
	}
	return nil, nil
}

// Fetch reads a pull request (its reviews with their comments, issue
// comments, labels and the GitHub workflow run result of its head commit) or
// an issue (title, body, comments and labels).
func (s *Source) Fetch(ctx context.Context, ref core.EntityRef) (core.EntitySnapshot, error) {
	if ref.Kind == KindRun {
		return s.fetchRun(ctx, ref)
	}
	repo, n, err := splitTarget(ref.ID)
	if err != nil {
		return core.EntitySnapshot{}, err
	}
	taken := s.clock.Now()
	if ref.Kind == KindIssue {
		return s.fetchIssue(ctx, ref, repo, n, taken)
	}
	base := fmt.Sprintf("/repos/%s/pulls/%d", repo, n)
	var pr pull
	if err := s.c.do(ctx, http.MethodGet, base, nil, &pr); err != nil {
		return core.EntitySnapshot{}, err
	}
	reviews, err := list[review](ctx, s.c, base+"/reviews")
	if err != nil {
		return core.EntitySnapshot{}, err
	}
	rcs, err := list[reviewComment](ctx, s.c, base+"/comments")
	if err != nil {
		return core.EntitySnapshot{}, err
	}
	ics, err := list[issueComment](ctx, s.c, fmt.Sprintf("/repos/%s/issues/%d/comments", repo, n))
	if err != nil {
		return core.EntitySnapshot{}, err
	}
	checks, err := s.fetchCI(ctx, repo, pr.Head.SHA)
	if err != nil {
		return core.EntitySnapshot{}, err
	}
	labels, by, err := s.labelActors(ctx, repo, n, pr.Labels, pr.UpdatedAt)
	if err != nil {
		return core.EntitySnapshot{}, err
	}
	mstate := "unknown"
	if pr.MergeableState != nil && *pr.MergeableState != "" {
		mstate = *pr.MergeableState
	}
	st := prState{HeadSHA: pr.Head.SHA, MergeableState: mstate, Repo: repo, Number: n, State: pr.State, Merged: pr.Merged, MergedBy: s.actorOf(ctx, repo, pr.MergedBy),
		Labels: labels, LabeledBy: by, Reviews: []rev{}, Comments: []comment{}, CI: checks}
	byReview := map[int64][]revComment{}
	for _, rc := range rcs {
		line := 0
		switch {
		case rc.Line != nil:
			line = *rc.Line
		case rc.OriginalLine != nil:
			line = *rc.OriginalLine
		}
		byReview[rc.ReviewID] = append(byReview[rc.ReviewID], revComment{ID: rc.ID, InReplyTo: rc.InReplyTo, Path: rc.Path, Line: line, Body: rc.Body})
	}
	for _, r := range reviews {
		cs := byReview[r.ID]
		if cs == nil {
			cs = []revComment{}
		}
		orc := len(cs) > 0 && (r.Body == "" || hasMarkerTag(r.Body))
		for _, c := range cs {
			orc = orc && hasMarkerTag(c.Body)
		}
		// A review written by orc is a bot's whatever the account; no lookup.
		author := toActor(&r.User)
		if !orc {
			author = s.actorOf(ctx, repo, &r.User)
		}
		st.Reviews = append(st.Reviews, rev{ID: r.ID, State: r.State, Body: r.Body, Author: author, Comments: cs, Orc: orc})
	}
	for _, c := range ics {
		st.Comments = append(st.Comments, s.toComment(ctx, repo, c))
	}
	data, err := toMap(st)
	if err != nil {
		return core.EntitySnapshot{}, err
	}
	return core.EntitySnapshot{Ref: ref, Data: data, TakenAt: taken}, nil
}

// issueState is the snapshot of an issue (EntitySnapshot.Data).
type issueState struct {
	Repo   string   `json:"repo"`
	Number int      `json:"number"`
	State  string   `json:"state"`
	Title  string   `json:"title"`
	Body   string   `json:"body"`
	Labels []string `json:"labels"`
	// LabeledBy is who added each label last (labelActors).
	LabeledBy map[string]actor `json:"labeled_by,omitempty"`
	// UnlabeledBy is who removed each label no longer on the issue last,
	// for the labels that were ever removed (issueLabels).
	UnlabeledBy map[string]actor `json:"unlabeled_by,omitempty"`
	Comments    []comment        `json:"comments"`
	// ClosedBy is who closed the issue; empty while it is open or when
	// GitHub names nobody.
	ClosedBy actor `json:"closed_by,omitzero"`
}

// GitHub may list a labeled event a moment after the label shows: a
// label without one on an entity updated within labelRecent is looked up
// again, up to labelRetries times labelRetryWait apart.
const (
	labelRecent    = time.Minute
	labelRetries   = 3
	labelRetryWait = time.Second
)

// labelActors returns the labels of an issue or a pull request with who
// added each one last, read from its labeled events. A label still without
// one after the retries (renamed since, or listed late) has an empty
// actor, which matches no author allowlist.
func (s *Source) labelActors(ctx context.Context, repo string, n int, ls []label, updated time.Time) ([]string, map[string]actor, error) {
	labels := []string{}
	if len(ls) == 0 {
		return labels, nil, nil
	}
	last := map[string]actor{}
	for try := 0; ; try++ {
		events, err := list[issueEvent](ctx, s.c, fmt.Sprintf("/repos/%s/issues/%d/events", repo, n))
		if err != nil {
			return nil, nil, err
		}
		for _, e := range events {
			if e.Event == "labeled" && e.Label != nil {
				last[e.Label.Name] = s.actorOf(ctx, repo, e.Actor)
			}
		}
		missing := slices.ContainsFunc(ls, func(l label) bool { _, ok := last[l.Name]; return !ok })
		if !missing || try == labelRetries || s.clock.Now().Sub(updated) >= labelRecent {
			break
		}
		select {
		case <-ctx.Done():
			return nil, nil, fmt.Errorf("label events of %s#%d: %w", repo, n, ctx.Err())
		case <-s.clock.After(labelRetryWait):
		}
	}
	by := map[string]actor{}
	for _, l := range ls {
		labels = append(labels, l.Name)
		by[l.Name] = last[l.Name]
	}
	return labels, by, nil
}

// issueLabels returns the labels of an issue with who added each one last
// and, for each label no longer on it whose latest label event is
// unlabeled, who removed it. It walks the events of the issue once, in
// order, and retries as labelActors does.
func (s *Source) issueLabels(ctx context.Context, repo string, n int, ls []label, updated time.Time) ([]string, map[string]actor, map[string]actor, error) {
	labels := []string{}
	for _, l := range ls {
		labels = append(labels, l.Name)
	}
	var added, removed map[string]actor
	for try := 0; ; try++ {
		events, err := list[issueEvent](ctx, s.c, fmt.Sprintf("/repos/%s/issues/%d/events", repo, n))
		if err != nil {
			return nil, nil, nil, err
		}
		added, removed = map[string]actor{}, map[string]actor{}
		for _, e := range events {
			if e.Label == nil {
				continue
			}
			switch e.Event {
			case "labeled":
				added[e.Label.Name] = s.actorOf(ctx, repo, e.Actor)
				delete(removed, e.Label.Name)
			case "unlabeled":
				removed[e.Label.Name] = s.actorOf(ctx, repo, e.Actor)
			}
		}
		missing := slices.ContainsFunc(ls, func(l label) bool { _, ok := added[l.Name]; return !ok })
		if !missing || try == labelRetries || s.clock.Now().Sub(updated) >= labelRecent {
			break
		}
		select {
		case <-ctx.Done():
			return nil, nil, nil, fmt.Errorf("label events of %s#%d: %w", repo, n, ctx.Err())
		case <-s.clock.After(labelRetryWait):
		}
	}
	var by map[string]actor
	if len(ls) > 0 {
		by = map[string]actor{}
		for _, l := range ls {
			by[l.Name] = added[l.Name]
		}
	}
	for _, l := range ls {
		delete(removed, l.Name)
	}
	if len(removed) == 0 {
		removed = nil
	}
	return labels, by, removed, nil
}

func (s *Source) fetchIssue(ctx context.Context, ref core.EntityRef, repo string, n int, taken time.Time) (core.EntitySnapshot, error) {
	base := fmt.Sprintf("/repos/%s/issues/%d", repo, n)
	var is issue
	if err := s.c.do(ctx, http.MethodGet, base, nil, &is); err != nil {
		return core.EntitySnapshot{}, err
	}
	ics, err := list[issueComment](ctx, s.c, base+"/comments")
	if err != nil {
		return core.EntitySnapshot{}, err
	}
	labels, by, removedBy, err := s.issueLabels(ctx, repo, n, is.Labels, is.UpdatedAt)
	if err != nil {
		return core.EntitySnapshot{}, err
	}
	st := issueState{Repo: repo, Number: n, State: is.State, Title: is.Title, Body: is.Body, Labels: labels, LabeledBy: by, UnlabeledBy: removedBy, Comments: []comment{}}
	if is.State == "closed" && is.ClosedBy != nil {
		st.ClosedBy = s.actorOf(ctx, repo, is.ClosedBy)
	}
	for _, c := range ics {
		st.Comments = append(st.Comments, s.toComment(ctx, repo, c))
	}
	data, err := toMap(st)
	if err != nil {
		return core.EntitySnapshot{}, err
	}
	return core.EntitySnapshot{Ref: ref, Data: data, TakenAt: taken}, nil
}

func toMap(v any) (map[string]any, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("snapshot: %w", err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("snapshot: %w", err)
	}
	return m, nil
}

func fromMap[T any](m map[string]any) (T, error) {
	var v T
	b, err := json.Marshal(m)
	if err != nil {
		return v, fmt.Errorf("snapshot: %w", err)
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return v, fmt.Errorf("snapshot: %w", err)
	}
	return v, nil
}

// runState is the snapshot of a GitHub workflow run (EntitySnapshot.Data).
type runState struct {
	Repo       string `json:"repo"`
	RunID      int64  `json:"run_id"`
	RunAttempt int    `json:"run_attempt"`
	URL        string `json:"url"`
	Workflow   string `json:"workflow"`
	Ref        string `json:"ref"`
	HeadSHA    string `json:"head_sha"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
}

// parseRunID splits "<org>/<repo>/actions/runs/<id>".
func parseRunID(id string) (string, int64, error) {
	repo, num, ok := strings.Cut(id, "/actions/runs/")
	n, err := strconv.ParseInt(num, 10, 64)
	if !ok || err != nil || n <= 0 || strings.Count(repo, "/") != 1 {
		return "", 0, fmt.Errorf("github run %q: expected org/repo/actions/runs/N", id)
	}
	return repo, n, nil
}

func (s *Source) fetchRun(ctx context.Context, ref core.EntityRef) (core.EntitySnapshot, error) {
	repo, id, err := parseRunID(ref.ID)
	if err != nil {
		return core.EntitySnapshot{}, err
	}
	taken := s.clock.Now()
	var r workflowRun
	if err := s.c.do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/actions/runs/%d", repo, id), nil, &r); err != nil {
		return core.EntitySnapshot{}, err
	}
	data, err := toMap(runState{Repo: repo, RunID: r.ID, RunAttempt: r.RunAttempt, URL: r.HTMLURL, Workflow: r.Name, Ref: r.HeadBranch,
		HeadSHA: r.HeadSHA, Status: r.Status, Conclusion: r.Conclusion})
	if err != nil {
		return core.EntitySnapshot{}, err
	}
	return core.EntitySnapshot{Ref: ref, Data: data, TakenAt: taken}, nil
}
