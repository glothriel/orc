package discord

import "testing"

func TestFormatParseThread(t *testing.T) {
	if got := FormatThread("1", "2"); got != "discord:1:2" {
		t.Fatalf("FormatThread = %q", got)
	}
	if got := FormatNodeKey("1", "2"); got != "1:2" {
		t.Fatalf("FormatNodeKey = %q", got)
	}
	for _, in := range []string{"discord:11:22", "11:22"} {
		g, th, err := ParseThread(in)
		if err != nil || g != "11" || th != "22" {
			t.Errorf("ParseThread(%q) = %q %q %v", in, g, th, err)
		}
	}
	for _, in := range []string{"", "discord:", "discord:1", "1", "1:", ":2", "a:2", "1:b", "discord:1:2:3", "1:2:3", "slack:1:2", "discord:1:2/x", "1: 2"} {
		if _, _, err := ParseThread(in); err == nil {
			t.Errorf("ParseThread(%q) accepted", in)
		}
	}
}
