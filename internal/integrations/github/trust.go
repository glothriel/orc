package github

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"orc/internal/core"
)

// Trusted decides which human actors are trusted: listed logins always,
// others when their repository permission is at least Permission.
type Trusted struct {
	// Logins are trusted without a lookup (case-insensitive).
	Logins []string
	// Permission is the minimum role: read, triage, write, maintain or
	// admin; empty means write.
	Permission string
}

// DefaultPermission is the threshold when Trusted.Permission is empty.
const DefaultPermission = "write"

// trustTTL is how long a permission lookup is cached.
const trustTTL = 5 * time.Minute

// PermissionRank returns the rank of a role (read < triage < write <
// maintain < admin) and false for an unknown one.
func PermissionRank(role string) (int, bool) {
	for i, name := range []string{"read", "triage", "write", "maintain", "admin"} {
		if strings.EqualFold(role, name) {
			return i + 1, true
		}
	}
	return 0, false
}

// collaboratorRole returns the role of login in repo: role_name when the
// API gives it (it tells triage and maintain apart), else permission.
func (c *Client) collaboratorRole(ctx context.Context, repo, login string) (string, error) {
	var res struct {
		Permission string `json:"permission"`
		RoleName   string `json:"role_name"`
	}
	path := fmt.Sprintf("/repos/%s/collaborators/%s/permission", repo, url.PathEscape(login))
	if err := c.do(ctx, http.MethodGet, path, nil, &res); err != nil {
		return "", err
	}
	if res.RoleName != "" {
		return res.RoleName, nil
	}
	return res.Permission, nil
}

type trustKey struct{ repo, login string }

type trustEntry struct {
	trusted bool
	expires time.Time
}

// trust resolves and caches whether a login is trusted in a repository.
type trust struct {
	c      *Client
	clock  core.Clock
	logins map[string]bool
	min    int

	mu    sync.Mutex
	cache map[trustKey]trustEntry
}

func newTrust(c *Client, clock core.Clock, cfg Trusted) *trust {
	t := &trust{c: c, clock: clock, logins: map[string]bool{}, cache: map[trustKey]trustEntry{}}
	for _, l := range cfg.Logins {
		t.logins[strings.ToLower(l)] = true
	}
	perm := cfg.Permission
	if perm == "" {
		perm = DefaultPermission
	}
	var ok bool
	if t.min, ok = PermissionRank(perm); !ok {
		t.min, _ = PermissionRank(DefaultPermission)
	}
	return t
}

// trusted reports whether login is trusted in repo; a failed lookup is
// not trusted and not cached.
func (t *trust) trusted(ctx context.Context, repo, login string) bool {
	if t.logins[strings.ToLower(login)] {
		return true
	}
	key := trustKey{repo, strings.ToLower(login)}
	now := t.clock.Now()
	t.mu.Lock()
	e, ok := t.cache[key]
	t.mu.Unlock()
	if ok && now.Before(e.expires) {
		return e.trusted
	}
	role, err := t.c.collaboratorRole(ctx, repo, login)
	if err != nil {
		return false
	}
	rank, _ := PermissionRank(role)
	res := rank >= t.min
	t.mu.Lock()
	t.cache[key] = trustEntry{trusted: res, expires: now.Add(trustTTL)}
	t.mu.Unlock()
	return res
}
