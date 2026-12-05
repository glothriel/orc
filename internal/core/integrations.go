package core

// PullRequestSpec describes a pull request to create or update.
type PullRequestSpec struct {
	Repo   string
	Head   string
	Base   string
	Title  string
	Body   string
	Labels []string
}

// PullRequest is a pull request of a hosting service.
type PullRequest struct {
	Repo   string
	Number int
	URL    string
}

// Repository is what a hosting service knows of a repository: the
// defaults of its manifest (base, description).
type Repository struct {
	DefaultBranch string
	Description   string
}

// CommentSpec is an idempotent comment: a comment carrying Marker is
// written at most once per target and updated instead of duplicated.
type CommentSpec struct {
	// Target is "org/repo#12" (GitHub) or an issue key "ABC-1" (Jira).
	Target string
	Marker string
	Body   string
}

// Comment is a written comment.
type Comment struct {
	ID  string
	URL string
}

// StartRequest starts a workflow run of the latest definition with a name.
type StartRequest struct {
	Definition string
	Subject    string
	Input      map[string]any
	// WorkflowRunID is generated when empty.
	WorkflowRunID string
	// TriggerKey is the dedupe key of the starting event (RunInput).
	TriggerKey string
}
