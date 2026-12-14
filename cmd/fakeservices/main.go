// Command fakeservices serves the fake GitHub and Jira of "make dev" on
// fixed addresses and plays the humans of the demo: it seeds the
// repository manifests, issue DEMO-1 and a human pull request, adds the
// label "agent" once orc is up, and merges the human pull request after
// orc posted its summary on the issue (the demo's last wait).
//
// Usage: fakeservices --seed examples/.work/seed
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	ghfake "orc/internal/integrations/github/fake"
	jirafake "orc/internal/integrations/jira/fake"
	slackfake "orc/internal/integrations/slack/fake"
	"orc/internal/sys"
)

// Credentials of the fakes; examples/dev/orc.yaml reads them from the
// environment variables set by make dev.
const (
	githubToken  = "demo-github-token"
	githubSecret = "demo-github-secret"
	jiraEmail    = "demo@example.com"
	jiraToken    = "demo-jira-token"
	jiraHook     = "demo-jira-hook"
	botAccount   = "orc-bot"
	// the fake Slack: the bot user, a human, the channel to ping the bot in
	slackToken   = "demo-slack-token"
	slackSecret  = "demo-slack-secret"
	slackBot     = "UORCBOT"
	slackChannel = "C0DEMO"
	issueKey     = "DEMO-1"
	// the issue text the planner gets
	demoSummary     = "Greeting"
	demoDescription = "Serve a greeting from the API, show it on the web and log it in the worker."
)

type options struct {
	github, jira, slack, orc, seed, repos string
}

func main() {
	var o options
	flag.StringVar(&o.github, "github", "127.0.0.1:8091", "address of the fake GitHub")
	flag.StringVar(&o.jira, "jira", "127.0.0.1:8092", "address of the fake Jira")
	flag.StringVar(&o.slack, "slack", "127.0.0.1:8093", "address of the fake Slack")
	flag.StringVar(&o.orc, "orc", "http://127.0.0.1:8080", "orc HTTP address (webhooks, /healthz)")
	flag.StringVar(&o.seed, "seed", "examples/.work/seed", "directory with <repo>/.orc/repo.yaml of the repositories that have a manifest")
	flag.StringVar(&o.repos, "repos", "demo/api,demo/web,demo/worker", "repositories (comma-separated)")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, o); err != nil {
		log.Fatalf("fakeservices: %v", err)
	}
}

func run(ctx context.Context, o options) error {
	clock := sys.NewClock()
	gh := ghfake.New(clock, botAccount, githubToken)
	jira := jirafake.New(clock, botAccount, jiraEmail, jiraToken)
	slack := slackfake.New(clock, slackBot, slackToken, slackSecret)
	slack.AddUser(slackBot, "orc", "")
	slack.AddUser("U0ALICE", "alice", "alice@example.com")
	slack.AddChannel(slackChannel, "demo")
	repos := strings.Split(o.repos, ",")
	for _, repo := range repos {
		gh.SetPermission(repo, "alice", "write")
		b, err := os.ReadFile(filepath.Join(o.seed, repo, ".orc", "repo.yaml"))
		if errors.Is(err, fs.ErrNotExist) {
			continue // no manifest: the defaults
		}
		if err != nil {
			return fmt.Errorf("manifest of %s: %w", repo, err)
		}
		gh.SetFile(repo, ".orc/repo.yaml", string(b))
	}
	human := gh.AddPR(repos[0], "docs/readme", "main", "Docs: README")
	jira.AddIssue(issueKey, "To Do")
	jira.SetText(issueKey, demoSummary, demoDescription)

	servers := []*http.Server{
		{Addr: o.github, Handler: gh.Handler(), ReadHeaderTimeout: 10 * time.Second},
		{Addr: o.jira, Handler: jira.Handler("http://" + o.jira), ReadHeaderTimeout: 10 * time.Second},
		{Addr: o.slack, Handler: slack.Handler("http://" + o.slack), ReadHeaderTimeout: 10 * time.Second},
	}
	errs := make(chan error, len(servers))
	for _, srv := range servers {
		go func() {
			if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errs <- fmt.Errorf("serve %s: %w", srv.Addr, err)
			}
		}()
	}
	defer func() {
		for _, srv := range servers {
			_ = srv.Shutdown(context.Background())
		}
		gh.Close()
		jira.Close()
		slack.Close()
	}()
	log.Printf("fake GitHub on http://%s, fake Jira on http://%s, fake Slack on http://%s (ping <@%s> in #demo)", o.github, o.jira, o.slack, slackBot)

	go play(ctx, o, gh, jira, slack, repos[0], human)
	select {
	case <-ctx.Done():
		return nil
	case err := <-errs:
		return err
	}
}

// play waits for orc, labels the issue and merges the human pull request
// after orc's summary comment.
func play(ctx context.Context, o options, gh *ghfake.GitHub, jira *jirafake.Jira, slack *slackfake.Slack, repo string, human int) {
	log.Printf("waiting for orc at %s", o.orc)
	if !poll(ctx, func() bool {
		resp, err := http.Get(o.orc + "/healthz") //nolint:noctx // short local probe
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}) {
		return
	}
	gh.SetWebhook(o.orc+"/hooks/github", githubSecret)
	jira.SetWebhook(o.orc + "/hooks/jira/" + jiraHook)
	slack.SetWebhook(o.orc + "/hooks/slack")
	jira.AddLabel(issueKey, "agent")
	log.Printf("%s: label agent added", issueKey)
	if !poll(ctx, func() bool {
		is, _ := jira.Issue(issueKey)
		for _, c := range is.Comments {
			if c.AccountID == botAccount && strings.Contains(c.Text, "Summary:") {
				return true
			}
		}
		return false
	}) {
		return
	}
	gh.MergePR(repo, human, ghfake.User{Login: "alice"})
	log.Printf("%s#%d merged by alice", repo, human)
}

// poll checks cond every second until it holds (true) or ctx is done.
func poll(ctx context.Context, cond func() bool) bool {
	for !cond() {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(time.Second):
		}
	}
	return true
}
