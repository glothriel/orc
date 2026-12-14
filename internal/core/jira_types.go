package core

// JiraIssueSummary is one hit of a Jira search: the fixed fields plus the
// requested ones (by field id), with empty values left out.
type JiraIssueSummary struct {
	Key     string         `json:"key"`
	Summary string         `json:"summary"`
	Status  string         `json:"status,omitempty"`
	Labels  []string       `json:"labels,omitempty"`
	Updated string         `json:"updated,omitempty"`
	Fields  map[string]any `json:"fields,omitempty"`
}

// JiraSearchPage is one page of a Jira search; NextPageToken is empty on the
// last page.
type JiraSearchPage struct {
	Issues        []JiraIssueSummary `json:"issues"`
	NextPageToken string             `json:"nextPageToken,omitempty"`
}

// JiraIssueDetail is a Jira issue as text: the fixed set plus the requested
// fields (keyed by the name or id asked for). Empty values are left out.
type JiraIssueDetail struct {
	Key         string         `json:"key"`
	Summary     string         `json:"summary"`
	Description string         `json:"description,omitempty"`
	Status      string         `json:"status,omitempty"`
	Type        string         `json:"type,omitempty"`
	Priority    string         `json:"priority,omitempty"`
	Labels      []string       `json:"labels,omitempty"`
	Components  []string       `json:"components,omitempty"`
	FixVersions []string       `json:"fix_versions,omitempty"`
	Assignee    string         `json:"assignee,omitempty"`
	Reporter    string         `json:"reporter,omitempty"`
	Parent      string         `json:"parent,omitempty"`
	Subtasks    []string       `json:"subtasks,omitempty"`
	Links       []string       `json:"links,omitempty"`
	Created     string         `json:"created,omitempty"`
	Updated     string         `json:"updated,omitempty"`
	Fields      map[string]any `json:"fields,omitempty"`
}

// JiraIssueComment is a comment of a Jira issue; Orc is true for a comment
// carrying orc's marker.
type JiraIssueComment struct {
	Author  string `json:"author"`
	Created string `json:"created"`
	Text    string `json:"text"`
	Orc     bool   `json:"orc,omitempty"`
}
