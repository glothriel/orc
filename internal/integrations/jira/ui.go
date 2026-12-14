package jira

import "orc/internal/core"

// uiEntries are the link icons of the jira plugin, drawn on a 16x16 grid.
func uiEntries() []core.UIEntry {
	return []core.UIEntry{
		{System: SourceName, Kind: "issue", Label: "Jira issue", Icon: []string{
			"M15.4 7.4 8.6.6 8 0 2.9 5.1.6 7.4a.8.8 0 0 0 0 1.2l4.7 4.7L8 16l5.1-5.1.1-.1 2.2-2.2a.8.8 0 0 0 0-1.2zM8 10.2 5.8 8 8 5.8 10.2 8z",
		}},
	}
}
