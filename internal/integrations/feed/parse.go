package feed

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

// Item is one entry of an RSS or Atom feed.
type Item struct {
	// ID is the guid or Atom id, else the link, else a hash of title and date.
	ID         string
	Title      string
	Link       string
	Published  time.Time // zero when the feed gives none
	Updated    time.Time // zero when the feed gives none
	Author     string
	Categories []string
	Summary    string
	Content    string
}

// Time is the published time, else the updated time; zero when neither.
func (i Item) Time() time.Time {
	if !i.Published.IsZero() {
		return i.Published
	}
	return i.Updated
}

type rssDoc struct {
	Items []rssItem `xml:"channel>item"`
}

type rssItem struct {
	GUID        string   `xml:"guid"`
	Title       string   `xml:"title"`
	Link        string   `xml:"link"`
	PubDate     string   `xml:"pubDate"`
	Date        string   `xml:"http://purl.org/dc/elements/1.1/ date"`
	Author      string   `xml:"author"`
	Creator     string   `xml:"http://purl.org/dc/elements/1.1/ creator"`
	Categories  []string `xml:"category"`
	Description string   `xml:"description"`
	Encoded     string   `xml:"http://purl.org/rss/1.0/modules/content/ encoded"`
}

type atomDoc struct {
	Author  atomPerson  `xml:"author"`
	Entries []atomEntry `xml:"entry"`
}

type atomPerson struct {
	Name  string `xml:"name"`
	Email string `xml:"email"`
}

type atomLink struct {
	Href string `xml:"href,attr"`
	Rel  string `xml:"rel,attr"`
}

type atomText struct {
	Text string `xml:",chardata"`
	Raw  string `xml:",innerxml"`
	Type string `xml:"type,attr"`
}

// value is the text of the element; for type="xhtml" the inner markup.
func (a atomText) value() string {
	if a.Type == "xhtml" {
		return strings.TrimSpace(a.Raw)
	}
	return a.Text
}

type atomEntry struct {
	ID         string       `xml:"id"`
	Title      atomText     `xml:"title"`
	Links      []atomLink   `xml:"link"`
	Published  string       `xml:"published"`
	Updated    string       `xml:"updated"`
	Authors    []atomPerson `xml:"author"`
	Categories []struct {
		Term string `xml:"term,attr"`
	} `xml:"category"`
	Summary atomText `xml:"summary"`
	Content atomText `xml:"content"`
}

var errNotFeed = errors.New("not an RSS 2.0 or Atom 1.0 feed")

// parseFeed parses an RSS 2.0 or Atom 1.0 document.
func parseFeed(body []byte) ([]Item, error) {
	dec := xml.NewDecoder(bytes.NewReader(body))
	dec.Strict = false
	dec.CharsetReader = func(_ string, r io.Reader) (io.Reader, error) { return r, nil }
	for {
		tok, err := dec.Token()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil, errNotFeed
			}
			return nil, fmt.Errorf("%w: %w", errNotFeed, err)
		}
		start, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		switch start.Name.Local {
		case "rss":
			var d rssDoc
			if err := dec.DecodeElement(&d, &start); err != nil {
				return nil, fmt.Errorf("%w: %w", errNotFeed, err)
			}
			return rssItems(d), nil
		case "feed":
			var d atomDoc
			if err := dec.DecodeElement(&d, &start); err != nil {
				return nil, fmt.Errorf("%w: %w", errNotFeed, err)
			}
			return atomItems(d), nil
		default:
			return nil, errNotFeed
		}
	}
}

func rssItems(d rssDoc) []Item {
	out := make([]Item, 0, len(d.Items))
	for _, e := range d.Items {
		it := Item{
			Title:   strings.TrimSpace(e.Title),
			Link:    strings.TrimSpace(e.Link),
			Summary: e.Description,
			Content: e.Encoded,
			Author:  firstNonEmpty(strings.TrimSpace(e.Creator), strings.TrimSpace(e.Author)),
		}
		it.Published = parseTime(firstNonEmpty(e.PubDate, e.Date))
		for _, c := range e.Categories {
			if c = strings.TrimSpace(c); c != "" {
				it.Categories = append(it.Categories, c)
			}
		}
		it.ID = itemID(strings.TrimSpace(e.GUID), it)
		out = append(out, it)
	}
	return out
}

func atomItems(d atomDoc) []Item {
	out := make([]Item, 0, len(d.Entries))
	for _, e := range d.Entries {
		it := Item{
			Title:     strings.TrimSpace(e.Title.value()),
			Summary:   e.Summary.value(),
			Content:   e.Content.value(),
			Published: parseTime(e.Published),
			Updated:   parseTime(e.Updated),
		}
		for _, l := range e.Links {
			if l.Rel == "" || l.Rel == "alternate" {
				it.Link = strings.TrimSpace(l.Href)
				break
			}
		}
		if it.Link == "" && len(e.Links) > 0 {
			it.Link = strings.TrimSpace(e.Links[0].Href)
		}
		a := d.Author
		if len(e.Authors) > 0 {
			a = e.Authors[0]
		}
		it.Author = firstNonEmpty(strings.TrimSpace(a.Name), strings.TrimSpace(a.Email))
		for _, c := range e.Categories {
			if c.Term != "" {
				it.Categories = append(it.Categories, c.Term)
			}
		}
		it.ID = itemID(strings.TrimSpace(e.ID), it)
		out = append(out, it)
	}
	return out
}

// itemID is the feed's id, else the link, else a hash of title and date.
func itemID(id string, it Item) string {
	if id != "" {
		return id
	}
	if it.Link != "" {
		return it.Link
	}
	h := sha256.Sum256([]byte(it.Title + "\n" + it.Time().UTC().Format(time.RFC3339)))
	return "sha256:" + hex.EncodeToString(h[:])
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}

func timeLayouts() []string {
	return []string{
		time.RFC1123Z, time.RFC1123, "Mon, 2 Jan 2006 15:04:05 -0700", "Mon, 2 Jan 2006 15:04:05 MST",
		"Mon, 2 Jan 2006 15:04 -0700", "2 Jan 2006 15:04:05 -0700",
		time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05", "2006-01-02",
	}
}

// parseTime reads an RFC 822 or RFC 3339 time in UTC; zero when empty or unreadable.
func parseTime(s string) time.Time {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}
	}
	for _, l := range timeLayouts() {
		if t, err := time.Parse(l, s); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}
