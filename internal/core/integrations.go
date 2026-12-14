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

// ReviewReplySpec is an idempotent reply in an inline review thread of a
// pull request: a reply carrying Marker is posted at most once.
type ReviewReplySpec struct {
	// Target is "org/repo#12".
	Target string
	// CommentID is a comment of the thread; a reply is redirected to the
	// thread root.
	CommentID int64
	Marker    string
	Body      string
}

// Comment is a written comment.
type Comment struct {
	ID  string
	URL string
}

// StartRequest starts a workflow run of the latest workflow with a name.
type StartRequest struct {
	Workflow string
	Subject  string
	Input    map[string]any
	// WorkflowRunID is generated when empty.
	WorkflowRunID string
	// TriggerKey is the dedupe key of the starting event (RunInput).
	TriggerKey string
}

// GitHubWorkflowRun is a GitHub workflow run: Status is queued,
// in_progress or completed; Conclusion (of a completed run) success,
// failure, cancelled, and so on, empty until then. Attempt is the latest
// attempt of a rerun run.
type GitHubWorkflowRun struct {
	Repo       string
	ID         int64
	URL        string
	Status     string
	Conclusion string
	Attempt    int
}

// WorkflowRunJob is a job of a GitHub workflow run whose log was read.
type WorkflowRunJob struct {
	ID         int64
	Name       string
	Workflow   string
	Conclusion string
}

// WorkflowRunLogs is the log text of the selected jobs of a GitHub workflow
// run (at most 1 MiB) and the jobs it holds.
type WorkflowRunLogs struct {
	Logs string
	Jobs []WorkflowRunJob
}
