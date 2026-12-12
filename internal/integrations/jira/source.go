package jira

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"time"

	"orc/internal/core"
)

// cursorLag is subtracted from the poll time.
const cursorLag = 2 * time.Minute

// HookTokenHeader carries the path token of /hooks/jira/<token> (set by
// the webhook handler of internal/events).
const HookTokenHeader = "X-Orc-Hook-Token"

type issueState struct {
	Issue       string    `json:"issue"`
	Summary     string    `json:"summary"`
	Description string    `json:"description"`
	Labels      []string  `json:"labels"`
	Status      string    `json:"status"`
	Comments    []comment `json:"comments"`
}

type actor struct {
	Login string `json:"login"`
	Name  string `json:"name"`
}

// comment is an issue comment; Orc is set when its body carries orc's
// marker (written by orc, whatever the account).
type comment struct {
	ID     string `json:"id"`
	Author actor  `json:"author"`
	Body   string `json:"body"`
	Orc    bool   `json:"orc,omitempty"`
}

// Source is the Jira core.Source of issues selected by the configured JQL.
type Source struct {
	c     *Client
	cfg   Config
	clock core.Clock
}

// NewSource returns the source.
func NewSource(c *Client, cfg Config, clock core.Clock) *Source {
	return &Source{c: c, cfg: cfg, clock: clock}
}

// Changed searches issues updated since the cursor. The bound is relative
// ("updated >= -Nm"), because absolute JQL dates are in the time zone of
// the Jira user; the next cursor is the time of this pass minus 2 minutes.
func (s *Source) Changed(ctx context.Context, since core.PollCursor) ([]core.EntityRef, core.PollCursor, error) {
	now := s.clock.Now()
	from := since.At
	if from.IsZero() {
		from = now.Add(-cursorLag)
	}
	minutes := int(math.Ceil(now.Sub(from).Minutes()))
	jql := fmt.Sprintf("updated >= -%dm", max(minutes, 1))
	if s.cfg.JQL != "" {
		jql = fmt.Sprintf("(%s) AND %s", s.cfg.JQL, jql)
	}
	var refs []core.EntityRef
	token := ""
	for {
		req := map[string]any{"jql": jql, "fields": []string{"updated"}, "maxResults": 100}
		if token != "" {
			req["nextPageToken"] = token
		}
		var res struct {
			Issues []struct {
				Key string `json:"key"`
			} `json:"issues"`
			NextPageToken string `json:"nextPageToken"`
		}
		if err := s.c.do(ctx, http.MethodPost, "/rest/api/3/search/jql", req, &res); err != nil {
			return nil, since, err
		}
		for _, is := range res.Issues {
			refs = append(refs, issueRef(is.Key))
		}
		if res.NextPageToken == "" {
			break
		}
		token = res.NextPageToken
	}
	return refs, core.PollCursor{Name: since.Name, At: now.Add(-cursorLag)}, nil
}

func issueRef(key string) core.EntityRef {
	return core.EntityRef{Source: SourceName, Kind: "issue", ID: key}
}

// Webhook checks the path token and returns the issue of the delivery.
func (s *Source) Webhook(ctx context.Context, headers map[string][]string, body []byte) ([]core.EntityRef, error) {
	got := http.Header(headers).Get(HookTokenHeader)
	want := s.cfg.WebhookToken
	if s.cfg.WebhookTokenFunc != nil {
		var err error
		if want, err = s.cfg.WebhookTokenFunc(ctx); err != nil {
			return nil, err
		}
	}
	if want == "" || subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
		return nil, fmt.Errorf("jira webhook token: %w", core.ErrUnauthorized)
	}
	var p struct {
		Issue *struct {
			Key string `json:"key"`
		} `json:"issue"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return nil, fmt.Errorf("jira webhook: %w", err)
	}
	if p.Issue == nil || p.Issue.Key == "" {
		return nil, nil
	}
	return []core.EntityRef{issueRef(p.Issue.Key)}, nil
}

// Subscribed returns nothing: Jira issues are found by the JQL search.
func (s *Source) Subscribed([]core.Subscription) []core.EntityRef { return nil }

// Fetch reads summary, description (ADF as plain text), labels, status
// and comments of an issue; a comment carrying orc's marker is orc's.
func (s *Source) Fetch(ctx context.Context, ref core.EntityRef) (core.EntitySnapshot, error) {
	taken := s.clock.Now()
	var is struct {
		Key    string `json:"key"`
		Fields struct {
			Summary     string   `json:"summary"`
			Description any      `json:"description"`
			Labels      []string `json:"labels"`
			Status      struct {
				Name string `json:"name"`
			} `json:"status"`
			Comment commentPage `json:"comment"`
		} `json:"fields"`
	}
	if err := s.c.do(ctx, http.MethodGet, fmt.Sprintf("/rest/api/3/issue/%s?fields=summary,description,labels,status,comment", ref.ID), nil, &is); err != nil {
		return core.EntitySnapshot{}, err
	}
	comments := is.Fields.Comment.Comments
	if len(comments) < is.Fields.Comment.Total {
		all, err := s.c.comments(ctx, ref.ID)
		if err != nil {
			return core.EntitySnapshot{}, err
		}
		comments = all
	}
	st := issueState{Issue: ref.ID, Summary: is.Fields.Summary, Description: TextOf(is.Fields.Description), Labels: is.Fields.Labels, Status: is.Fields.Status.Name, Comments: []comment{}}
	if st.Labels == nil {
		st.Labels = []string{}
	}
	for _, c := range comments {
		st.Comments = append(st.Comments, comment{ID: c.ID, Author: actor{Login: c.Author.AccountID, Name: c.Author.DisplayName},
			Body: TextOf(c.Body), Orc: markerOf(c.Body) != ""})
	}
	data, err := convert[map[string]any](st)
	if err != nil {
		return core.EntitySnapshot{}, err
	}
	return core.EntitySnapshot{Ref: ref, Data: data, TakenAt: taken}, nil
}

func convert[T any](v any) (T, error) {
	var out T
	b, err := json.Marshal(v)
	if err != nil {
		return out, fmt.Errorf("snapshot: %w", err)
	}
	if err := json.Unmarshal(b, &out); err != nil {
		return out, fmt.Errorf("snapshot: %w", err)
	}
	return out, nil
}
