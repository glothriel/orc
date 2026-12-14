package oci

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"orc/internal/core"
)

func repoSource(t *testing.T, w Watch, handle http.HandlerFunc) *Source {
	t.Helper()
	c := tagRegistry(t, handle)
	return NewSource(map[string]Registry{"r": {Watch: []Watch{w}}}, map[string]*registryProxy{"r": c.p}, &fakeClock{t: time.Unix(1000, 0)})
}

func TestSourceFetchFiltersAndReadsDigests(t *testing.T) {
	s := repoSource(t, Watch{Repository: "team/app", Tags: []string{"v*"}}, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/tags/list") {
			_, _ = w.Write([]byte(`{"tags":["v1","v2","latest"]}`))
			return
		}
		tag := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		w.Header().Set("Docker-Content-Digest", "sha256:"+tag)
		w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
	})
	refs, _, err := s.Changed(context.Background(), core.PollCursor{})
	if err != nil || len(refs) != 1 || refs[0].ID != "r/team/app" {
		t.Fatalf("refs %v, %v", refs, err)
	}
	snap, err := s.Fetch(context.Background(), refs[0])
	if err != nil {
		t.Fatal(err)
	}
	st, _ := convert[repoState](snap.Data)
	if st.Registry != "r" || st.Repository != "team/app" || len(st.Tags) != 2 || st.Tags["v2"].Digest != "sha256:v2" || st.Tags["v1"].MediaType != "application/vnd.oci.image.manifest.v1+json" {
		t.Errorf("state %+v", st)
	}
}

func TestSourceFetchErrors(t *testing.T) {
	handle := func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/gone/"):
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"errors":[{"code":"NAME_UNKNOWN"}]}`))
		case strings.Contains(r.URL.Path, "/many/"):
			var b strings.Builder
			b.WriteString(`{"tags":[`)
			for i := 0; i <= MaxTags; i++ {
				if i > 0 {
					b.WriteString(",")
				}
				fmt.Fprintf(&b, `"t%d"`, i)
			}
			b.WriteString(`]}`)
			_, _ = w.Write([]byte(b.String()))
		default:
			w.WriteHeader(http.StatusForbidden)
		}
	}
	c := tagRegistry(t, handle)
	s := NewSource(map[string]Registry{"r": {Watch: []Watch{{Repository: "gone"}, {Repository: "many"}, {Repository: "denied"}}}},
		map[string]*registryProxy{"r": c.p}, &fakeClock{})
	ctx := context.Background()
	snap, err := s.Fetch(ctx, repoRef("r/gone"))
	if err != nil {
		t.Fatalf("gone: %v", err)
	}
	if st, _ := convert[repoState](snap.Data); len(st.Tags) != 0 {
		t.Errorf("gone has tags: %+v", st)
	}
	if _, err := s.Fetch(ctx, repoRef("r/many")); err == nil || !strings.Contains(err.Error(), "tags globs") {
		t.Errorf("many: %v", err)
	}
	if _, err := s.Fetch(ctx, repoRef("r/denied")); err == nil {
		t.Error("403: want error")
	}
	// A failing repository does not hide the others.
	refs, _, _ := s.Changed(ctx, core.PollCursor{})
	if len(refs) != 3 {
		t.Errorf("refs %v", refs)
	}
	if _, err := s.Fetch(ctx, repoRef("r/unwatched")); err == nil {
		t.Error("unwatched: want error")
	}
	if _, err := s.Webhook(ctx, nil, nil); err == nil {
		t.Error("webhook: want error")
	}
}
