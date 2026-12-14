package main

import (
	"sort"
	"testing"
)

func TestBundledPluginsContributeLinkIcons(t *testing.T) {
	var got []string
	for _, p := range bundledPlugins() {
		for _, e := range p.Offline(nil).UI {
			got = append(got, e.System+"/"+e.Kind)
		}
	}
	sort.Strings(got)
	want := []string{"discord/thread", "github/comment", "github/issue", "github/pull_request", "jira/issue", "slack/thread"}
	if len(got) != len(want) {
		t.Fatalf("link icons = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("link icons = %v, want %v", got, want)
		}
	}
}
