package feed

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"orc/internal/secret"
	"orc/internal/sys"
)

const rssFixture = `<?xml version="1.0"?>
<rss version="2.0" xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:content="http://purl.org/rss/1.0/modules/content/">
<channel><title>t</title>
<item><guid>g1</guid><title>One</title><link>https://x.test/1</link><pubDate>Mon, 02 Jan 2006 15:04:05 +0000</pubDate>
<dc:creator>Ann</dc:creator><category>a</category><category>b</category>
<description>&lt;p&gt;sum&lt;/p&gt;</description><content:encoded><![CDATA[<p>full</p>]]></content:encoded></item>
<item><title>Two</title><link>https://x.test/2</link></item>
<item><title>Three</title><pubDate>Tue, 03 Jan 2006 10:00:00 GMT</pubDate></item>
</channel></rss>`

const atomFixture = `<?xml version="1.0" encoding="utf-8"?>
<feed xmlns="http://www.w3.org/2005/Atom"><title>t</title><author><name>Feed Author</name></author>
<entry><id>urn:1</id><title>One</title><link rel="alternate" href="https://x.test/1"/>
<published>2024-01-02T03:04:05+02:00</published><updated>2024-02-01T00:00:00Z</updated>
<author><name>Bob</name></author><category term="go"/><summary>s</summary><content type="html">&lt;b&gt;c&lt;/b&gt;</content></entry>
<entry><title>Two</title><link href="https://x.test/2"/><updated>2024-03-01T00:00:00Z</updated></entry>
<entry><title>Three</title></entry>
</feed>`

func TestParseRSS(t *testing.T) {
	items, err := parseFeed([]byte(rssFixture))
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 3 {
		t.Fatalf("%d items", len(items))
	}
	a := items[0]
	if a.ID != "g1" || a.Title != "One" || a.Link != "https://x.test/1" || a.Author != "Ann" ||
		a.Summary != "<p>sum</p>" || a.Content != "<p>full</p>" || len(a.Categories) != 2 ||
		!a.Published.Equal(time.Date(2006, 1, 2, 15, 4, 5, 0, time.UTC)) {
		t.Errorf("item 1 = %+v", a)
	}
	if items[1].ID != "https://x.test/2" || !items[1].Time().IsZero() {
		t.Errorf("item 2 = %+v", items[1])
	}
	if !strings.HasPrefix(items[2].ID, "sha256:") || items[2].Published.IsZero() {
		t.Errorf("item 3 = %+v", items[2])
	}
}

func TestParseAtom(t *testing.T) {
	items, err := parseFeed([]byte(atomFixture))
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 3 {
		t.Fatalf("%d items", len(items))
	}
	a := items[0]
	if a.ID != "urn:1" || a.Link != "https://x.test/1" || a.Author != "Bob" || a.Content != "<b>c</b>" ||
		!a.Published.Equal(time.Date(2024, 1, 2, 1, 4, 5, 0, time.UTC)) ||
		!a.Updated.Equal(time.Date(2024, 2, 1, 0, 0, 0, 0, time.UTC)) || len(a.Categories) != 1 {
		t.Errorf("entry 1 = %+v", a)
	}
	b := items[1]
	if b.ID != "https://x.test/2" || b.Author != "Feed Author" || !b.Published.IsZero() ||
		!b.Time().Equal(b.Updated) {
		t.Errorf("entry 2 = %+v", b)
	}
	if !strings.HasPrefix(items[2].ID, "sha256:") || !items[2].Time().IsZero() {
		t.Errorf("entry 3 = %+v", items[2])
	}
}

func TestParseNotAFeed(t *testing.T) {
	for _, body := range []string{"", "<html><body>hi</body></html>", "plain text", `{"a":1}`} {
		if _, err := parseFeed([]byte(body)); err == nil {
			t.Errorf("%q parsed", body)
		}
	}
}

func testClient(t *testing.T, h http.HandlerFunc, headers map[string]string) *client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return newClient(map[string]Feed{"f": {URL: srv.URL + "/feed", Headers: headers}}, secret.NewResolver(sys.NewClock()))
}

func TestFetchSendsResolvedHeaders(t *testing.T) {
	t.Setenv("FEED_TEST_TOKEN", "s3cret")
	var got string
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(rssFixture))
	}, map[string]string{"Authorization": "env:FEED_TEST_TOKEN"})
	items, err := c.fetch(context.Background(), "f")
	if err != nil || len(items) != 3 {
		t.Fatalf("%v %d", err, len(items))
	}
	if got != "s3cret" {
		t.Errorf("Authorization = %q", got)
	}
}

func TestFetchErrors(t *testing.T) {
	status := testClient(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(404) }, nil)
	if _, err := status.fetch(context.Background(), "f"); err == nil || !strings.Contains(err.Error(), `"f"`) || !strings.Contains(err.Error(), "404") {
		t.Errorf("status: %v", err)
	}
	html := testClient(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("<html></html>")) }, nil)
	if _, err := html.fetch(context.Background(), "f"); err == nil || !strings.Contains(err.Error(), `"f"`) {
		t.Errorf("html: %v", err)
	}
	big := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("x", maxBody+1)))
	}, nil)
	if _, err := big.fetch(context.Background(), "f"); err == nil || !strings.Contains(err.Error(), "8 MiB") {
		t.Errorf("big: %v", err)
	}
	if _, err := status.fetch(context.Background(), "nope"); err == nil || !strings.Contains(err.Error(), `"nope"`) {
		t.Errorf("unknown: %v", err)
	}
	bad := testClient(t, func(http.ResponseWriter, *http.Request) {}, map[string]string{"X": "env:FEED_TEST_UNSET_VAR"})
	if _, err := bad.fetch(context.Background(), "f"); err == nil {
		t.Error("unresolved ref passed")
	}
}
