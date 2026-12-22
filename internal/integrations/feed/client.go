package feed

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"sort"
	"time"

	"orc/internal/secret"
)

const (
	requestTimeout = 30 * time.Second
	maxBody        = 8 << 20
)

// client fetches the configured feeds by name.
type client struct {
	feeds   map[string]Feed
	secrets *secret.Resolver
	http    *http.Client
}

func newClient(feeds map[string]Feed, secrets *secret.Resolver) *client {
	return &client{feeds: feeds, secrets: secrets, http: &http.Client{Timeout: requestTimeout}}
}

// fetch reads and parses the feed of that name. Errors name the feed, never a
// URL or a header value.
func (c *client) fetch(ctx context.Context, name string) ([]Item, error) {
	f, ok := c.feeds[name]
	if !ok {
		return nil, fmt.Errorf("feed %q is not in plugins.feed.feeds", name)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.URL, nil)
	if err != nil {
		return nil, fmt.Errorf("feed %q: bad request", name)
	}
	req.Header.Set("Accept", "application/rss+xml, application/atom+xml, application/xml, text/xml;q=0.9, */*;q=0.5")
	hs := make([]string, 0, len(f.Headers))
	for h := range f.Headers {
		hs = append(hs, h)
	}
	sort.Strings(hs)
	for _, h := range hs {
		v, err := c.secrets.Resolve(ctx, f.Headers[h])
		if err != nil {
			return nil, fmt.Errorf("feed %q: header %s: %w", name, h, err)
		}
		req.Header.Set(h, v)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		// the error of net/http carries the URL; keep only its cause
		if ctx.Err() != nil {
			return nil, fmt.Errorf("feed %q: %w", name, ctx.Err())
		}
		return nil, fmt.Errorf("feed %q: request failed: %s", name, rootCause(err))
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("feed %q: status %d", name, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return nil, fmt.Errorf("feed %q: reading the body: %s", name, rootCause(err))
	}
	if len(body) > maxBody {
		return nil, fmt.Errorf("feed %q: body is over %d MiB", name, maxBody>>20)
	}
	items, err := parseFeed(body)
	if err != nil {
		return nil, fmt.Errorf("feed %q: %w", name, err)
	}
	return items, nil
}

func rootCause(err error) string {
	for {
		u, ok := err.(interface{ Unwrap() error })
		if !ok || u.Unwrap() == nil {
			return err.Error()
		}
		err = u.Unwrap()
	}
}
