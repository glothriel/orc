package oci

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"orc/internal/cp"
	"orc/internal/secret"
)

// tagRegistry serves a bearer-protected registry with a paged tag list.
func tagRegistry(t *testing.T, handle http.HandlerFunc) client {
	t.Helper()
	t.Setenv("OCI_CT_USER", "u")
	t.Setenv("OCI_CT_PASS", "p")
	var regURL string
	realm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, ok := r.BasicAuth(); !ok || u != "u" || p != "p" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"token":"TOK","expires_in":300}`))
	}))
	t.Cleanup(realm.Close)
	reg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/" {
			w.Header().Set("Www-Authenticate", fmt.Sprintf(`Bearer realm="%s",service="reg"`, realm.URL))
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Header.Get("Authorization") != "Bearer TOK" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		handle(w, r)
	}))
	t.Cleanup(reg.Close)
	regURL = reg.URL
	clock := &fakeClock{t: time.Unix(1000, 0)}
	px, err := newProxy("r", Registry{URL: regURL, Username: "env:OCI_CT_USER", Password: "env:OCI_CT_PASS"}, secret.NewResolver(clock), newTokens(clock, nil))
	if err != nil {
		t.Fatal(err)
	}
	return client{px}
}

func TestListTagsPagination(t *testing.T) {
	var calls atomic.Int32
	c := tagRegistry(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Query().Get("last") {
		case "":
			w.Header().Set("Link", `</v2/team/app/tags/list?last=b&n=2>; rel="next"`)
			_, _ = w.Write([]byte(`{"name":"team/app","tags":["a","b"]}`))
		case "b":
			w.Header().Set("Link", `<http://elsewhere.invalid/v2/team/app/tags/list?last=d&n=2>; rel="next"`)
			_, _ = w.Write([]byte(`{"tags":["c","d"]}`))
		default:
			_, _ = w.Write([]byte(`{"tags":["e"]}`))
		}
	})
	tags, err := c.listTags(context.Background(), "team/app")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(tags, ","); got != "a,b,c,d,e" || calls.Load() != 3 {
		t.Errorf("tags = %s, calls = %d", got, calls.Load())
	}
}

func TestListTagsNullAndErrors(t *testing.T) {
	c := tagRegistry(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/none/"):
			_, _ = w.Write([]byte(`{"name":"none","tags":null}`))
		case strings.Contains(r.URL.Path, "/gone/"):
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"errors":[{"code":"NAME_UNKNOWN"}]}`))
		default:
			w.WriteHeader(http.StatusForbidden)
		}
	})
	if tags, err := c.listTags(context.Background(), "none"); err != nil || len(tags) != 0 {
		t.Errorf("none: %v, %v", tags, err)
	}
	_, err := c.listTags(context.Background(), "gone")
	var re *registryError
	if !errors.As(err, &re) || re.Status != 404 || !re.has("NAME_UNKNOWN") {
		t.Errorf("gone: %v", err)
	}
	_, err = c.listTags(context.Background(), "secret")
	if !errors.As(err, &re) || re.Status != 403 || re.has("NAME_UNKNOWN") {
		t.Errorf("secret: %v", err)
	}
}

func TestManifestHead(t *testing.T) {
	var accept string
	c := tagRegistry(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodHead {
			t.Errorf("method %s", r.Method)
		}
		if strings.HasSuffix(r.URL.Path, "/nodigest") {
			return
		}
		accept = r.Header.Get("Accept")
		w.Header().Set("Docker-Content-Digest", "sha256:abc")
		w.Header().Set("Content-Type", "application/vnd.oci.image.index.v1+json; charset=utf-8")
	})
	d, mt, err := c.manifestHead(context.Background(), "team/app", "v1")
	if err != nil || d != "sha256:abc" || mt != "application/vnd.oci.image.index.v1+json" {
		t.Errorf("got %q %q %v", d, mt, err)
	}
	for _, want := range []string{"image.manifest.v1+json", "image.index.v1+json", "docker.distribution.manifest.v2+json", "manifest.list.v2+json"} {
		if !strings.Contains(accept, want) {
			t.Errorf("Accept %q lacks %s", accept, want)
		}
	}
	if _, _, err := c.manifestHead(context.Background(), "team/app", "nodigest"); err == nil {
		t.Error("no digest: want error")
	}
}

func TestClientCredentialError(t *testing.T) {
	c := tagRegistry(t, func(http.ResponseWriter, *http.Request) {})
	t.Setenv("OCI_CT_PASS", "wrong")
	c.p.tokens = newTokens(&fakeClock{t: time.Unix(1000, 0)}, nil)
	_, err := c.listTags(context.Background(), "x")
	if !errors.Is(err, cp.ErrScript) {
		t.Errorf("err = %v", err)
	}
}
