package jira

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"orc/internal/core"
)

// accessTTL is how long a successful check holds.
const accessTTL = 5 * time.Minute

// access checks before a search that the credentials authenticate. A
// failure is not cached.
type access struct {
	c     *Client
	clock core.Clock

	mu   sync.Mutex
	okAt time.Time
}

func newAccess(clock core.Clock) *access {
	return &access{clock: clock}
}

// check fails with an error wrapping core.ErrUnauthorized when /myself
// answers 401. Keys of projects the account cannot see are logged as a
// warning (once per change) and do not fail the check. It calls Client.do,
// so it cannot recurse into a search.
func (a *access) check(ctx context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.clock.Now()
	if !a.okAt.IsZero() && now.Sub(a.okAt) < accessTTL {
		return nil
	}
	if err := a.c.do(ctx, http.MethodGet, "/rest/api/3/myself", nil, nil); err != nil {
		if !errors.Is(err, core.ErrUnauthorized) {
			// Not an authentication answer (network, 5xx): the search
			// reports it itself.
			return nil
		}
		email, _, _ := a.c.creds(ctx)
		return fmt.Errorf("jira credentials do not authenticate (api_url %s, email %q): %w; "+
			"a token with scopes works only with api_url set to the Atlassian API gateway (https://api.atlassian.com/ex/jira/<cloudId>)",
			a.c.base, email, err)
	}
	a.okAt = now
	return nil
}
