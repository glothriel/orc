package feed

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"orc/internal/core"
)

func items() []Item {
	t := func(d int) time.Time { return time.Date(2024, 1, d, 0, 0, 0, 0, time.UTC) }
	return []Item{
		{ID: "none", Title: "no time"},
		{ID: "old", Published: t(1)},
		{ID: "new", Published: t(3)},
		{ID: "upd", Published: t(1), Updated: t(5)},
		{ID: "mid", Updated: t(2)},
	}
}

func ids(p core.FeedPage) string {
	var s []string
	for _, i := range p.Items {
		s = append(s, i.ID)
	}
	return strings.Join(s, ",")
}

func TestSelectItems(t *testing.T) {
	since := time.Date(2024, 1, 3, 0, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		q         core.FeedQuery
		want      string
		truncated bool
	}{
		"all newest first":  {core.FeedQuery{Limit: 50}, "upd,new,mid,old,none", false},
		"limit":             {core.FeedQuery{Limit: 2}, "upd,new", true},
		"since inclusive":   {core.FeedQuery{Limit: 50, Since: since}, "upd,new", false},
		"since drops times": {core.FeedQuery{Limit: 50, Since: since.Add(time.Second)}, "upd", false},
		"id":                {core.FeedQuery{Limit: 50, ID: "mid"}, "mid", false},
		"no match":          {core.FeedQuery{Limit: 50, ID: "x"}, "", false},
	} {
		p := selectItems(items(), tc.q)
		if ids(p) != tc.want || p.Truncated != tc.truncated || p.Items == nil {
			t.Errorf("%s: %q truncated=%v", name, ids(p), p.Truncated)
		}
	}
	p := selectItems(items(), core.FeedQuery{Limit: 50, ID: "new"})
	if p.Items[0].Published != "2024-01-03T00:00:00Z" || p.Items[0].Updated != "" || p.Items[0].Categories == nil {
		t.Errorf("%+v", p.Items[0])
	}
}

func TestReaderItems(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(rssFixture)) }, nil)
	r := newReader(c)
	p, err := r.Items(context.Background(), core.FeedQuery{Feed: "f", Limit: 1})
	if err != nil || len(p.Items) != 1 || !p.Truncated {
		t.Fatalf("%v %+v", err, p)
	}
	if _, err := r.Items(context.Background(), core.FeedQuery{Feed: "nope", Limit: 1}); err == nil {
		t.Error("unknown feed passed")
	}
}
