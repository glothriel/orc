package bwitem

import (
	"errors"
	"strings"
	"testing"
)

func TestParseKey(t *testing.T) {
	for _, c := range []struct{ key, item, field, err string }{
		{"a/b", "a", "b", ""},
		{"a/b/c", "a/b", "c", ""},
		{"abc", "", "", "want bwcli:<item>/<field>"},
		{"/f", "", "", "want"},
		{"i/", "", "", "want"},
		{"", "", "", "want"},
	} {
		item, field, err := ParseKey("bwcli:"+c.key, c.key)
		if c.err == "" {
			if err != nil || item != c.item || field != c.field {
				t.Errorf("%q: %q %q %v", c.key, item, field, err)
			}
		} else if err == nil || !strings.Contains(err.Error(), c.err) || !strings.Contains(err.Error(), "bwcli:"+c.key) {
			t.Errorf("%q: err %v", c.key, err)
		}
	}
}

func TestValue(t *testing.T) {
	it := &Item{Notes: "n", Fields: []Field{{"api", "k"}, {"blank", ""}}}
	it.Login.Username, it.Login.Password = "u", "p"
	totp := func() (string, bool, error) { return "123456", true, nil }
	none := func() (string, bool, error) { return "", false, nil }
	boom := func() (string, bool, error) { return "", false, errors.New("boom") }
	for _, c := range []struct {
		field string
		totp  TOTP
		want  string
		err   string
	}{
		{"username", nil, "u", ""},
		{"password", nil, "p", ""},
		{"notes", nil, "n", ""},
		{"api", nil, "k", ""},
		{"totp", totp, "123456", ""},
		{"totp", none, "", "no totp"},
		{"totp", nil, "", "no totp"},
		{"totp", boom, "", "boom"},
		{"blank", nil, "", "empty"},
		{"missing", nil, "", `no field "missing"`},
	} {
		got, err := it.Value("bwcli:i/"+c.field, c.field, c.totp)
		if c.err == "" && (err != nil || got != c.want) {
			t.Errorf("%s: %q %v", c.field, got, err)
		}
		if c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err) || !strings.HasPrefix(err.Error(), "bwcli:i/"+c.field)) {
			t.Errorf("%s: err %v", c.field, err)
		}
	}
	empty := &Item{}
	if _, err := empty.Value("r", "password", nil); err == nil {
		t.Error("empty password accepted")
	}
}

func TestPickByName(t *testing.T) {
	items := []Item{{ID: "1", Name: "a"}, {ID: "2", Name: "ab"}, {ID: "3", Name: "b"}, {ID: "4", Name: "b"}}
	if it, err := PickByName(items, "a"); err != nil || it.ID != "1" {
		t.Errorf("a: %v %v", it, err)
	}
	if _, err := PickByName(items, "A"); err == nil {
		t.Error("case-insensitive match")
	}
	if _, err := PickByName(items, "zz"); err == nil {
		t.Error("zero matches accepted")
	}
	if _, err := PickByName(items, "b"); err == nil || !strings.Contains(err.Error(), "2 items") {
		t.Errorf("b: %v", err)
	}
}
