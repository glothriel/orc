package oci

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

const (
	maxListBody = 8 << 20
	maxPages    = 1000
	// manifestAccept lists the manifest and index types of OCI and Docker.
	manifestAccept = "application/vnd.oci.image.manifest.v1+json, application/vnd.oci.image.index.v1+json, " +
		"application/vnd.docker.distribution.manifest.v2+json, application/vnd.docker.distribution.manifest.list.v2+json"
)

var nextLink = regexp.MustCompile(`<([^>]*)>\s*;[^,]*rel="?next"?`)

// registryError is a registry answer of status 400 or more.
type registryError struct {
	Status int
	Codes  []string
	Path   string
}

func (e *registryError) Error() string {
	return fmt.Sprintf("registry %s: status %d %s", e.Path, e.Status, strings.Join(e.Codes, ","))
}

// has reports whether the registry's error body carried code.
func (e *registryError) has(code string) bool {
	for _, c := range e.Codes {
		if c == code {
			return true
		}
	}
	return false
}

// client reads tags and manifests of one registry's repositories.
type client struct{ p *registryProxy }

func (c client) do(ctx context.Context, method, repo string, u *url.URL, accept string) (*http.Response, error) {
	tok, err := c.p.bearer(ctx, "repository:"+repo+":pull")
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("registry %s: %w", u.Path, err)
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	resp, err := c.p.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("registry %s: %w", u.Path, err)
	}
	if resp.StatusCode >= 400 {
		defer func() { _ = resp.Body.Close() }()
		e := &registryError{Status: resp.StatusCode, Path: u.Path}
		if method != http.MethodHead {
			var body struct {
				Errors []struct {
					Code string `json:"code"`
				} `json:"errors"`
			}
			if json.NewDecoder(io.LimitReader(resp.Body, maxTokenBody)).Decode(&body) == nil {
				for _, er := range body.Errors {
					e.Codes = append(e.Codes, er.Code)
				}
			}
		}
		return nil, e
	}
	return resp, nil
}

func (c client) url(path string) *url.URL {
	u := *c.p.base
	u.Path = strings.TrimRight(u.Path, "/") + path
	return &u
}

// listTags returns every tag of repo, following Link rel="next".
func (c client) listTags(ctx context.Context, repo string) ([]string, error) {
	u := c.url("/v2/" + repo + "/tags/list")
	var tags []string
	for page := 0; page < maxPages; page++ {
		resp, err := c.do(ctx, http.MethodGet, repo, u, "")
		if err != nil {
			return nil, err
		}
		var body struct {
			Tags []string `json:"tags"`
		}
		err = json.NewDecoder(io.LimitReader(resp.Body, maxListBody)).Decode(&body)
		link := resp.Header.Get("Link")
		_ = resp.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("registry %s: bad tag list: %w", u.Path, err)
		}
		tags = append(tags, body.Tags...)
		m := nextLink.FindStringSubmatch(link)
		if m == nil {
			return tags, nil
		}
		ref, err := url.Parse(m[1])
		if err != nil {
			return nil, fmt.Errorf("registry %s: bad Link header: %w", u.Path, err)
		}
		u = c.url("")
		u = u.ResolveReference(ref)
		// The next page stays on the registry the credentials belong to.
		u.Scheme, u.Host = c.p.base.Scheme, c.p.base.Host
	}
	return nil, fmt.Errorf("registry %s: more than %d pages of tags", u.Path, maxPages)
}

// manifestHead returns the digest and media type of a tag's manifest.
func (c client) manifestHead(ctx context.Context, repo, tag string) (digest, mediaType string, err error) {
	u := c.url("/v2/" + repo + "/manifests/" + tag)
	resp, err := c.do(ctx, http.MethodHead, repo, u, manifestAccept)
	if err != nil {
		return "", "", err
	}
	_ = resp.Body.Close()
	digest = resp.Header.Get("Docker-Content-Digest")
	if digest == "" {
		return "", "", fmt.Errorf("registry %s: no Docker-Content-Digest", u.Path)
	}
	mediaType = resp.Header.Get("Content-Type")
	if i := strings.Index(mediaType, ";"); i >= 0 {
		mediaType = strings.TrimSpace(mediaType[:i])
	}
	return digest, mediaType, nil
}
