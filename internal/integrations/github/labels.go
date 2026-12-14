package github

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"net/http"
	"strings"
)

// Labels installs labels in the configured repositories.
type Labels struct {
	c     *Client
	repos []string
}

// NewLabels returns an installer for repos (org/name, or org/* for every
// repository of the organization).
func NewLabels(c *Client, repos []string) *Labels { return &Labels{c: c, repos: repos} }

// labelColor is the colour of a label: six hex digits from the FNV-1a hash
// of the name, so it is the same on every call.
func labelColor(name string) string {
	h := fnv.New32a()
	_, _ = h.Write([]byte(name))
	return fmt.Sprintf("%06x", h.Sum32()%0x1000000)
}

// Ensure creates the labels missing in each repository. Existing labels
// are left as they are. Errors are joined after everything was tried.
func (l *Labels) Ensure(ctx context.Context, names []string) error {
	var errs []error
	for _, pattern := range l.repos {
		repos, err := l.expand(ctx, pattern)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, repo := range repos {
			for _, name := range names {
				err := l.c.do(ctx, http.MethodPost, "/repos/"+repo+"/labels", map[string]string{"name": name, "color": labelColor(name)}, nil)
				// 422 is GitHub's already_exists answer for a repeated name
				var se *StatusError
				if errors.As(err, &se) && se.Status == http.StatusUnprocessableEntity {
					continue
				}
				if err != nil {
					errs = append(errs, err)
				}
			}
		}
	}
	return errors.Join(errs...)
}

func (l *Labels) expand(ctx context.Context, pattern string) ([]string, error) {
	org, ok := strings.CutSuffix(pattern, "/*")
	if !ok {
		return []string{pattern}, nil
	}
	rs, err := list[struct {
		FullName string `json:"full_name"`
	}](ctx, l.c, "/orgs/"+org+"/repos")
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(rs))
	for _, r := range rs {
		out = append(out, r.FullName)
	}
	return out, nil
}
