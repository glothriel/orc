// Package fake is an in-memory GitHub: it implements the pull request,
// comment and repository file boundaries directly and serves the REST
// endpoints used by the GitHub client and source over httptest, on the
// same state. Tests add issues, reviews, comments, labels, merges and
// workflow runs.
// Issues and pull requests share the numbers of a repository, as on
// GitHub.
package fake

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"time"

	"orc/internal/core"
)

// User is a GitHub account.
type User struct {
	Login string
	Bot   bool
}

// ReviewComment is a line comment of a review.
type ReviewComment struct {
	// ID is assigned by AddReview when zero; InReplyTo is the ID of the
	// thread root for a reply, 0 for a root comment.
	ID        int64
	InReplyTo int64
	Path      string
	Line      int
	Body      string
}

type review struct {
	id       int64
	user     User
	state    string
	body     string
	comments []ReviewComment
}

type comment struct {
	id   int64
	user User
	body string
}

// labelEvent is a "labeled" or "unlabeled" issue event: who added or
// removed which label.
type labelEvent struct {
	id    int64
	kind  string // "labeled" or "unlabeled"
	label string
	user  User
	at    time.Time
}

// PR is the state of a pull request.
type PR struct {
	Repo    string
	Number  int
	Title   string
	Body    string
	Head    string
	HeadSHA string
	Base    string
	State   string
	Merged  bool
	// Locked is a pull request that refuses new comments.
	Locked   bool
	Method   string
	MergedBy User
	Labels   []string
	// Mergeable is GitHub's mergeable_state ("" = not computed yet, null).
	Mergeable   string
	Updated     time.Time
	reviews     []review
	comments    []comment
	labelEvents []labelEvent
}

// Issue is the state of an issue.
type Issue struct {
	Repo   string
	Number int
	Title  string
	Body   string
	State  string
	// StateReason is why it was closed (completed, not_planned).
	StateReason string
	ClosedBy    User
	Labels      []string
	Updated     time.Time
	comments    []comment
	labelEvents []labelEvent
}

// Merger is called for every merge of a pull request (SetMerger); an
// error leaves the pull request open and the merge API answers 405.
type Merger func(pr PR, method string) error

// GitHub is the fake.
type GitHub struct {
	mu     sync.Mutex
	clock  core.Clock
	token  string
	bot    User
	nextID int64
	prs    map[string]*PR
	issues map[string]*Issue
	files  map[string]string
	// branches per repository: "repo" -> names (AddBranch)
	branches map[string]map[string]bool
	repos    map[string]core.Repository
	runs     map[string][]*run
	// declared workflow inputs (DeclareWorkflowInputs) and repositories that return no run details (NoRunDetails)
	workflowInputs map[string][]string
	noDetails      bool
	untitled       bool
	// labels created per repository: name -> colour; labelDenied repositories answer 403
	labels      map[string]map[string]string
	labelDenied map[string]bool
	// labelEventLag hides labeled and unlabeled events younger than it (DelayLabelEvents)
	labelEventLag time.Duration
	// roles of collaborators, "repo#login" (lower case) -> role (SetPermission)
	roles  map[string]string
	merger Merger
	app    *App
	// tokensIssued counts installation tokens (App)
	tokensIssued  int
	tokenRequests []string
	// requests served, "METHOD /path" (Requests)
	requests []string
	srv      *httptest.Server
	// webhook delivery (SetWebhook)
	hookURL, hookSecret string
	hooks               sync.WaitGroup
}

// New returns an empty fake; bot is the account used by the boundaries;
// token, when set, is required by the server as a bearer token.
func New(clock core.Clock, bot, token string) *GitHub {
	return &GitHub{clock: clock, token: token, bot: User{Login: bot, Bot: true}, nextID: 1000,
		prs: map[string]*PR{}, issues: map[string]*Issue{}, files: map[string]string{}, branches: map[string]map[string]bool{}, repos: map[string]core.Repository{},
		runs: map[string][]*run{}, workflowInputs: map[string][]string{}, labels: map[string]map[string]string{}, labelDenied: map[string]bool{}, roles: map[string]string{}}
}

// SetMerger installs a hook run on every merge (tests move git branches
// with it); nil turns it off.
func (g *GitHub) SetMerger(m Merger) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.merger = m
}

func key(repo string, n int) string { return fmt.Sprintf("%s#%d", repo, n) }

func (g *GitHub) id() int64 { g.nextID++; return g.nextID }

func (g *GitHub) pr(repo string, n int) (*PR, error) {
	p, ok := g.prs[key(repo, n)]
	if !ok {
		return nil, fmt.Errorf("pull request %s: %w", key(repo, n), core.ErrNotFound)
	}
	return p, nil
}

func (g *GitHub) touch(p *PR) { p.Updated = g.clock.Now(); g.notifyLocked(p) }

// AddPR opens a pull request and returns its number.
func (g *GitHub) AddPR(repo, head, base, title string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.addPRLocked(repo, head, base, title, "")
}

// nextNumberLocked is the next number of a repository (issues and pull
// requests share them).
func (g *GitHub) nextNumberLocked(repo string) int {
	n := len(g.prsOf(repo)) + 1
	for _, is := range g.issues {
		if is.Repo == repo {
			n++
		}
	}
	return n
}

// AddIssue opens an issue and returns its number.
func (g *GitHub) AddIssue(repo, title, body string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	is := &Issue{Repo: repo, Number: g.nextNumberLocked(repo), Title: title, Body: body, State: "open", Labels: []string{}}
	g.issues[key(repo, is.Number)] = is
	g.touchIssue(is)
	return is.Number
}

// SetIssueText changes the title and body of an issue.
func (g *GitHub) SetIssueText(repo string, n int, title, body string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	is := g.issues[key(repo, n)]
	is.Title, is.Body = title, body
	g.touchIssue(is)
}

// CloseIssue closes an issue; u is the closer GitHub reports (an empty
// login reports none).
func (g *GitHub) CloseIssue(repo string, n int, u User) {
	g.mu.Lock()
	defer g.mu.Unlock()
	is := g.issues[key(repo, n)]
	is.State, is.ClosedBy = "closed", u
	g.touchIssue(is)
}

// ReopenIssue reopens a closed issue.
func (g *GitHub) ReopenIssue(repo string, n int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	is := g.issues[key(repo, n)]
	is.State, is.ClosedBy = "open", User{}
	g.touchIssue(is)
}

// Issue returns a copy of an issue.
func (g *GitHub) Issue(repo string, n int) (Issue, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	is, ok := g.issues[key(repo, n)]
	if !ok {
		return Issue{}, false
	}
	c := *is
	c.Labels = append([]string(nil), is.Labels...)
	c.comments = append([]comment(nil), is.comments...)
	return c, true
}

// issuesOf and prsOf take a repository or org/* (every repository of org).
func (g *GitHub) issuesOf(repo string) []*Issue {
	var out []*Issue
	for _, is := range g.issues {
		if inScope(repo, is.Repo) {
			out = append(out, is)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Number < out[j].Number })
	return out
}

func (g *GitHub) touchIssue(is *Issue) { is.Updated = g.clock.Now(); g.notifyIssueLocked(is) }

// thread is what pull requests and issues share: comments, labels and
// the events of adding them.
type thread struct {
	comments    *[]comment
	labels      *[]string
	labelEvents *[]labelEvent
	touch       func()
}

func (g *GitHub) threadLocked(repo string, n int) (thread, error) {
	if p, ok := g.prs[key(repo, n)]; ok {
		return thread{comments: &p.comments, labels: &p.Labels, labelEvents: &p.labelEvents, touch: func() { g.touch(p) }}, nil
	}
	if is, ok := g.issues[key(repo, n)]; ok {
		return thread{comments: &is.comments, labels: &is.Labels, labelEvents: &is.labelEvents, touch: func() { g.touchIssue(is) }}, nil
	}
	return thread{}, fmt.Errorf("issue or pull request %s: %w", key(repo, n), core.ErrNotFound)
}

func (g *GitHub) addPRLocked(repo, head, base, title, body string) int {
	n := g.nextNumberLocked(repo)
	p := &PR{Repo: repo, Number: n, Title: title, Body: body, Head: head, HeadSHA: headSHA(repo, n, head), Base: base, State: "open", Labels: []string{}}
	g.touch(p)
	g.prs[key(repo, n)] = p
	return n
}

func (g *GitHub) prsOf(repo string) []*PR {
	var out []*PR
	for _, p := range g.prs {
		if inScope(repo, p.Repo) {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Number < out[j].Number })
	return out
}

// PR returns a copy of a pull request.
func (g *GitHub) PR(repo string, n int) (PR, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	p, ok := g.prs[key(repo, n)]
	if !ok {
		return PR{}, false
	}
	c := *p
	c.Labels = append([]string(nil), p.Labels...)
	return c, true
}

// headSHA is the deterministic head commit (40 hex digits, as a Git
// SHA-1) of a new pull request.
func headSHA(repo string, n int, head string) string {
	sum := sha256.Sum256([]byte(key(repo, n) + ":" + head))
	return hex.EncodeToString(sum[:20])
}

// SetHeadSHA moves the head commit of a pull request (a push to its
// branch, which updates the pull request).
func (g *GitHub) SetHeadSHA(repo string, n int, sha string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	p := g.prs[key(repo, n)]
	p.HeadSHA = sha
	g.touch(p)
}

// SetMergeableState sets the mergeable_state of a pull request ("dirty" =
// conflicts, "clean", "blocked"...; "" or "unknown" = not computed yet,
// served as null or "unknown"). A change of the base does not update the
// pull request, so the update time stays.
func (g *GitHub) SetMergeableState(repo string, n int, state string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.prs[key(repo, n)].Mergeable = state
}

// AddReview submits a review (state APPROVED, CHANGES_REQUESTED,
// COMMENTED or PENDING) and returns its ID.
func (g *GitHub) AddReview(repo string, n int, u User, state, body string, comments ...ReviewComment) int64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	p := g.prs[key(repo, n)]
	comments = append([]ReviewComment(nil), comments...)
	for i := range comments {
		if comments[i].ID == 0 {
			comments[i].ID = g.id()
		}
	}
	r := review{id: g.id(), user: u, state: state, body: body, comments: comments}
	p.reviews = append(p.reviews, r)
	g.touch(p)
	return r.id
}

// AddComment adds a comment to an issue or a pull request and returns
// its ID.
func (g *GitHub) AddComment(repo string, n int, u User, body string) int64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	th, err := g.threadLocked(repo, n)
	if err != nil {
		panic(err)
	}
	c := comment{id: g.id(), user: u, body: body}
	*th.comments = append(*th.comments, c)
	th.touch()
	return c.id
}

// Comments returns the comment bodies of an issue or a pull request.
func (g *GitHub) Comments(repo string, n int) []string {
	return g.CommentsBy(repo, n, "")
}

// CommentsBy returns the comment bodies of an issue or a pull request
// written by login ("" = everybody).
func (g *GitHub) CommentsBy(repo string, n int, login string) []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []string
	if th, err := g.threadLocked(repo, n); err == nil {
		for _, c := range *th.comments {
			if login == "" || c.user.Login == login {
				out = append(out, c.body)
			}
		}
	}
	return out
}

// AddLabel adds a label to an issue or a pull request as u.
func (g *GitHub) AddLabel(repo string, n int, u User, label string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	th, err := g.threadLocked(repo, n)
	if err != nil {
		panic(err)
	}
	g.addLabelsLocked(th, u, label)
}

// RemoveLabel removes a label from an issue or a pull request.
// u is the actor of the unlabeled event.
func (g *GitHub) RemoveLabel(repo string, n int, label string, u User) {
	g.mu.Lock()
	defer g.mu.Unlock()
	th, err := g.threadLocked(repo, n)
	if err != nil {
		panic(err)
	}
	g.removeLabelLocked(th, u, label)
}

// removeLabelLocked removes a label from the thread and reports whether
// it was there; when it was, it records an unlabeled event by u.
func (g *GitHub) removeLabelLocked(th thread, u User, label string) bool {
	var keep []string
	for _, l := range *th.labels {
		if l != label {
			keep = append(keep, l)
		}
	}
	found := len(keep) != len(*th.labels)
	*th.labels = append([]string{}, keep...)
	if found {
		*th.labelEvents = append(*th.labelEvents, labelEvent{id: g.id(), kind: "unlabeled", label: label, user: u, at: g.clock.Now()})
	}
	th.touch()
	return found
}

// addLabelsLocked adds the labels missing on the thread as u, each with
// a labeled event (as on GitHub, a label already present adds none).
func (g *GitHub) addLabelsLocked(th thread, u User, labels ...string) {
	for _, l := range labels {
		if !contains(*th.labels, l) {
			*th.labels = append(*th.labels, l)
			*th.labelEvents = append(*th.labelEvents, labelEvent{id: g.id(), kind: "labeled", label: l, user: u, at: g.clock.Now()})
		}
	}
	th.touch()
}

// MergePR merges a pull request as u (a merge commit); when the merger
// fails the pull request stays open.
func (g *GitHub) MergePR(repo string, n int, u User) {
	g.mu.Lock()
	defer g.mu.Unlock()
	p := g.prs[key(repo, n)]
	_ = g.mergeLocked(p, u, "merge")
}

func (g *GitHub) mergeLocked(p *PR, u User, method string) error {
	if g.merger != nil {
		if err := g.merger(*p, method); err != nil {
			return fmt.Errorf("merge %s: %w", key(p.Repo, p.Number), err)
		}
	}
	p.Merged, p.State, p.MergedBy, p.Method = true, "closed", u, method
	g.touch(p)
	return nil
}

// ClosePR closes a pull request without merging.
func (g *GitHub) ClosePR(repo string, n int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	p := g.prs[key(repo, n)]
	p.State = "closed"
	g.touch(p)
}

// Closer is the close boundary of the fake (GitHub.Close stops the server).
type Closer struct{ g *GitHub }

// Closer returns the close boundary of the fake.
func (g *GitHub) Closer() Closer { return Closer{g} }

// Close closes a pull request or an issue like the real boundary: a
// target that is already closed is left as it is and gets no comment;
// reason applies to an issue only.
func (c Closer) Close(_ context.Context, repo string, n int, body, reason string) error {
	g := c.g
	g.mu.Lock()
	defer g.mu.Unlock()
	th, err := g.threadLocked(repo, n)
	if err != nil {
		return err
	}
	if p, ok := g.prs[key(repo, n)]; ok {
		if p.State != "open" {
			return nil
		}
		if body != "" {
			*th.comments = append(*th.comments, comment{id: g.id(), user: g.bot, body: body})
		}
		p.State = "closed"
		g.touch(p)
		return nil
	}
	is := g.issues[key(repo, n)]
	if is.State != "open" {
		return nil
	}
	if body != "" {
		*th.comments = append(*th.comments, comment{id: g.id(), user: g.bot, body: body})
	}
	is.State, is.StateReason, is.ClosedBy = "closed", reason, g.bot
	g.touchIssue(is)
	return nil
}

// AddBranch creates a branch of a repository.
func (g *GitHub) AddBranch(repo, branch string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.branches[repo] == nil {
		g.branches[repo] = map[string]bool{}
	}
	g.branches[repo][branch] = true
}

// HasBranch reports whether a branch of a repository exists.
func (g *GitHub) HasBranch(repo, branch string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.branches[repo][branch]
}

// Delete deletes a branch; one that does not exist is not an error, as
// with the real boundary (which also refuses branches the CP does not
// allow; the fake allows all).
func (g *GitHub) Delete(_ context.Context, repo, branch string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.branches[repo], branch)
	return nil
}

// DefaultBranch is the default branch of a repository not set with
// SetRepo (every repository exists in the fake, as created on GitHub).
const DefaultBranch = "main"

// SetRepo sets the default branch and description of a repository.
func (g *GitHub) SetRepo(repo, defaultBranch, description string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.repos[repo] = core.Repository{DefaultBranch: defaultBranch, Description: description}
}

func (g *GitHub) repoLocked(repo string) core.Repository {
	if r, ok := g.repos[repo]; ok {
		return r
	}
	return core.Repository{DefaultBranch: DefaultBranch}
}

// SetFile stores a file of a repository on its default branch.
func (g *GitHub) SetFile(repo, path, content string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.files[repo+":"+strings.TrimLeft(path, "/")] = content
}

// Requests returns the requests served so far as "METHOD /path" (without
// the query).
func (g *GitHub) Requests() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.requests...)
}

// Server returns the HTTP server of the fake (started on first use;
// closed by Close).
func (g *GitHub) Server() *httptest.Server {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.srv == nil {
		g.srv = httptest.NewServer(g.handler())
	}
	return g.srv
}

// Close stops the server and waits for webhook deliveries.
func (g *GitHub) Close() {
	g.mu.Lock()
	srv := g.srv
	g.srv = nil
	g.mu.Unlock()
	if srv != nil {
		srv.Close()
	}
	g.hooks.Wait()
}

// ---- boundaries -------------------------------------------------------

// Ensure creates a pull request from spec.Head or updates the open one.
func (g *GitHub) Ensure(_ context.Context, spec core.PullRequestSpec) (core.PullRequest, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	p := g.ensureLocked(spec.Repo, spec.Head, spec.Base, spec.Title, spec.Body)
	th, _ := g.threadLocked(p.Repo, p.Number)
	g.addLabelsLocked(th, g.bot, spec.Labels...)
	return core.PullRequest{Repo: p.Repo, Number: p.Number, URL: htmlURL(p.Repo, p.Number)}, nil
}

// List returns the label names of an issue or a pull request.
func (g *GitHub) List(_ context.Context, repo string, n int) ([]string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	th, err := g.threadLocked(repo, n)
	if err != nil {
		return nil, err
	}
	return append([]string{}, *th.labels...), nil
}

// Add adds labels as the bot.
func (g *GitHub) Add(_ context.Context, repo string, n int, labels []string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	th, err := g.threadLocked(repo, n)
	if err != nil {
		return err
	}
	g.addLabelsLocked(th, g.bot, labels...)
	return nil
}

// Remove removes labels; a missing one is ignored.
func (g *GitHub) Remove(_ context.Context, repo string, n int, labels []string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	th, err := g.threadLocked(repo, n)
	if err != nil {
		return err
	}
	for _, l := range labels {
		g.removeLabelLocked(th, g.bot, l)
	}
	return nil
}

func (g *GitHub) ensureLocked(repo, head, base, title, body string) *PR {
	for _, p := range g.prsOf(repo) {
		if p.Head == head && p.State == "open" {
			p.Title, p.Body, p.Base = title, body, base
			g.touch(p)
			return p
		}
	}
	return g.prs[key(repo, g.addPRLocked(repo, head, base, title, body))]
}

func htmlURL(repo string, n int) string {
	return fmt.Sprintf("https://github.test/%s/pull/%d", repo, n)
}

// Merge merges a pull request; an already merged one is left as it is.
func (g *GitHub) Merge(_ context.Context, repo string, number int, method string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	p, err := g.pr(repo, number)
	if err != nil {
		return err
	}
	if !p.Merged {
		return g.mergeLocked(p, g.bot, method)
	}
	return nil
}

// MarkerTag is how a marker is embedded in a comment body (same as the
// real client).
func MarkerTag(marker string) string { return "<!-- orc:" + marker + " -->" }

// Upsert writes the comment or updates the one carrying the marker.
func (g *GitHub) Upsert(_ context.Context, spec core.CommentSpec) (core.Comment, error) {
	repo, num, _ := strings.Cut(spec.Target, "#")
	var n int
	if _, err := fmt.Sscanf(num, "%d", &n); err != nil {
		return core.Comment{}, fmt.Errorf("target %q: %w", spec.Target, core.ErrNotFound)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	th, err := g.threadLocked(repo, n)
	if err != nil {
		return core.Comment{}, err
	}
	body := spec.Body + "\n\n" + MarkerTag(spec.Marker)
	c := g.upsertLocked(th, body, MarkerTag(spec.Marker))
	return core.Comment{ID: fmt.Sprint(c.id), URL: commentURL(repo, n, c.id)}, nil
}

func (g *GitHub) upsertLocked(th thread, body, tag string) comment {
	cs := *th.comments
	for i, c := range cs {
		if strings.Contains(c.body, tag) {
			cs[i].body = body
			return cs[i]
		}
	}
	c := comment{id: g.id(), user: g.bot, body: body}
	*th.comments = append(cs, c)
	th.touch()
	return c
}

func commentURL(repo string, n int, id int64) string {
	return fmt.Sprintf("%s#issuecomment-%d", htmlURL(repo, n), id)
}

// Repo returns the default branch and description of a repository.
func (g *GitHub) Repo(_ context.Context, repo string) (core.Repository, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.repoLocked(repo), nil
}

// Read returns a file of a repository (any ref reads the default branch).
func (g *GitHub) Read(_ context.Context, repo, _, path string) ([]byte, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	c, ok := g.files[repo+":"+strings.TrimLeft(path, "/")]
	if !ok {
		return nil, fmt.Errorf("file %s:%s: %w", repo, path, core.ErrNotFound)
	}
	return []byte(c), nil
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// inScope reports whether repo is scope or, for scope org/*, of org.
func inScope(scope, repo string) bool {
	if org, ok := strings.CutSuffix(scope, "/*"); ok {
		repoOrg, _, _ := strings.Cut(repo, "/")
		return strings.EqualFold(org, repoOrg) // GitHub names are case-insensitive
	}
	return scope == repo
}

// SetLabel makes a label exist in a repository (colour may be empty).
func (g *GitHub) SetLabel(repo, name, color string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.labels[repo] == nil {
		g.labels[repo] = map[string]string{}
	}
	g.labels[repo][name] = color
}

// DelayLabelEvents makes /issues/{n}/events list a labeled or unlabeled event only d
// after it happened, as GitHub may list it after the label shows.
func (g *GitHub) DelayLabelEvents(d time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.labelEventLag = d
}

// DenyLabels makes creating labels in a repository fail with 403.
func (g *GitHub) DenyLabels(repo string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.labelDenied[repo] = true
}

// Labels returns the labels of a repository, name -> colour.
func (g *GitHub) Labels(repo string) map[string]string {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := map[string]string{}
	for n, c := range g.labels[repo] {
		out[n] = c
	}
	return out
}

// SetPermission sets the role of a login in a repository: read, triage,
// write, maintain or admin; users never set are "none".
func (g *GitHub) SetPermission(repo, login, role string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.roles[roleKey(repo, login)] = role
}

func roleKey(repo, login string) string { return repo + "#" + strings.ToLower(login) }

// LockPR locks a pull request: it refuses new comments.
func (g *GitHub) LockPR(repo string, n int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.prs[key(repo, n)].Locked = true
}

// ReviewComments returns the inline review comments of a pull request in
// the order they were written.
func (g *GitHub) ReviewComments(repo string, n int) []ReviewComment {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []ReviewComment
	for _, rv := range g.prs[key(repo, n)].reviews {
		out = append(out, rv.comments...)
	}
	return out
}
