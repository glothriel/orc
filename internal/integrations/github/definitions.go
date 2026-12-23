package github

import (
	"embed"

	"orc/internal/core"
)

//go:embed doc
var docFS embed.FS

// prose returns the embedded markdown of doc/<name>.md.
func prose(name string) func() string {
	return func() string {
		b, err := docFS.ReadFile("doc/" + name + ".md")
		if err != nil {
			panic(err)
		}
		return string(b)
	}
}

const whereControlPlane = "control plane"

func errorField() core.Field {
	return core.Field{Name: "error", Type: "string", Meaning: "why the node failed, when it did"}
}

func donePorts(done, failed string) []core.Port {
	return []core.Port{{Name: "done", When: done}, {Name: "failed", When: failed}}
}

// nodeDefs are the definitions of the nine github.* node types by type.
func nodeDefs() map[string]core.NodeDef {
	out := map[string]core.NodeDef{}
	for _, d := range nodeDefList() {
		out[d.Type] = d
	}
	return out
}

func nodeDefList() []core.NodeDef {
	return []core.NodeDef{
		{
			Type:    "github.pr",
			Summary: "Creates the pull request of a branch, or updates the open one.",
			Where:   whereControlPlane,
			Keys: []core.Key{
				{Name: "title", Kind: core.KindString, Templated: true, Default: "the head branch", Meaning: "pull request title"},
				{Name: "body", Kind: core.KindString, Templated: true, Default: "empty", Meaning: "pull request description"},
				{Name: "labels", Kind: core.KindAny, Templated: true, Meaning: "labels to set; must render to a string or a list of strings"},
				{Name: "repo", Kind: core.KindString, Templated: true, Default: "workspace.repo", Meaning: "the repository, `org/repo`"},
				{Name: "head", Kind: core.KindString, Templated: true, Default: "workspace.branch", Meaning: "the branch to merge"},
				{Name: "base", Kind: core.KindString, Templated: true, Default: "workspace.from, then the manifest base, then the default branch", Meaning: "the branch to merge into"},
			},
			Ports: donePorts("the pull request is created or updated", "the pull request could not be created"),
			Outputs: []core.Field{
				{Name: "pr", Type: "integer", Meaning: "the pull request number"},
				{Name: "url", Type: "string", Meaning: "the pull request URL"},
				{Name: "repo", Type: "string", Meaning: "the repository"},
				{Name: "base", Type: "string", Meaning: "the base branch"},
				errorField(),
			},
			Prose: prose("github.pr"),
		},
		{
			Type:    "github.comment",
			Summary: "Writes a comment on a pull request, or updates the one this node run already wrote.",
			Where:   whereControlPlane,
			Keys: []core.Key{
				{Name: "target", Kind: core.KindAny, Required: true, Templated: true, Meaning: "the pull request, `org/repo#N`, `#N` or a number; a bare number uses `workspace.repo`"},
				{Name: "body", Kind: core.KindString, Required: true, Templated: true, Meaning: "comment text"},
				{Name: "as", Kind: core.KindString, Templated: true, Meaning: "a role name; the comment starts with the banner `> **orc** · <as>`"},
			},
			Ports: donePorts("the comment is written", "the comment could not be written"),
			Outputs: []core.Field{
				{Name: "url", Type: "string", Meaning: "the comment URL"},
				{Name: "id", Type: "string", Meaning: "the comment id"},
				errorField(),
			},
			Prose: prose("github.comment"),
		},
		{
			Type:    "github.review_reply",
			Summary: "Posts a reply into an inline review thread of a pull request, or returns the reply this node run already posted.",
			Where:   whereControlPlane,
			Keys: []core.Key{
				{Name: "target", Kind: core.KindAny, Required: true, Templated: true, Meaning: "the pull request, `org/repo#N`, `#N` or a number; a bare number uses `workspace.repo`"},
				{Name: "comment_id", Kind: core.KindAny, Required: true, Templated: true, Meaning: "a comment of the thread, as in `comments[].comment_id` of the event `github.pr_review_submitted`; a reply is redirected to the thread root"},
				{Name: "body", Kind: core.KindString, Required: true, Templated: true, Meaning: "reply text"},
				{Name: "as", Kind: core.KindString, Templated: true, Meaning: "a role name; the reply starts with the banner `> **orc** · <as>`"},
			},
			Ports: donePorts("the reply is posted", "the reply could not be posted"),
			Outputs: []core.Field{
				{Name: "url", Type: "string", Meaning: "the reply URL"},
				{Name: "id", Type: "string", Meaning: "the reply id"},
				errorField(),
			},
			Prose: prose("github.review_reply"),
		},
		{
			Type:    "github.labels",
			Summary: "Removes and adds labels on an existing issue or pull request. Removal can match a prefix, so a workflow can show its stage as one label of a group.",
			Where:   whereControlPlane,
			Keys: []core.Key{
				{Name: "issue", Kind: core.KindAny, Templated: true, Meaning: "exactly one of `issue`/`pr`: the issue or pull request, `org/repo#N`, `github:org/repo#N`, `#N` or a number; a bare number uses `workspace.repo`"},
				{Name: "pr", Kind: core.KindAny, Templated: true, Meaning: "exactly one of `issue`/`pr`; same as `issue`, both resolve the same way"},
				{Name: "add", Kind: core.KindAny, Templated: true, Meaning: "at least one of `add`/`remove`: a label or a list of labels to add; GitHub creates labels missing in the repository"},
				{Name: "remove", Kind: core.KindAny, Templated: true, Meaning: "at least one of `add`/`remove`: a label or a list of labels to remove; an entry ending in `*` removes every label with that prefix"},
			},
			Ports: donePorts("the labels are changed", "the target is unknown or GitHub refused"),
			Outputs: []core.Field{
				{Name: "labels", Type: "list", Meaning: "the final label names of the target"},
				errorField(),
			},
			Prose: prose("github.labels"),
		},
		{
			Type:    "github.branch.delete",
			Summary: "Deletes a branch of a repository, with the control plane's GitHub token.",
			Where:   whereControlPlane,
			Keys: []core.Key{
				{Name: "repo", Kind: core.KindString, Required: true, Templated: true, Meaning: "the repository, `org/repo`"},
				{Name: "branch", Kind: core.KindString, Required: true, Templated: true, Meaning: "the branch to delete"},
			},
			Ports: donePorts("the branch is deleted or does not exist", "the repository or branch is not allowed, or GitHub refused"),
			Outputs: []core.Field{
				{Name: "repo", Type: "string", Meaning: "the repository"},
				{Name: "branch", Type: "string", Meaning: "the deleted branch"},
				errorField(),
			},
			Prose: prose("github.branch.delete"),
		},
		{
			Type:    "github.close",
			Summary: "Closes a pull request or an issue, with an optional comment.",
			Where:   whereControlPlane,
			Keys: []core.Key{
				{Name: "pr", Kind: core.KindAny, Required: true, Templated: true, Meaning: "the pull request or issue, `org/repo#N`, `#N` or a number; a bare number uses `workspace.repo`"},
				{Name: "comment", Kind: core.KindString, Templated: true, Meaning: "posted on the target before it is closed"},
				{Name: "reason", Kind: core.KindString, Templated: true, Default: "not_planned", Meaning: "why an issue is closed, `not_planned` or `completed`; a pull request is closed without a reason"},
			},
			Ports:   donePorts("the target is closed or was already closed", "the target is missing, the comment could not be posted or the reason is invalid"),
			Outputs: []core.Field{errorField()},
			Prose:   prose("github.close"),
		},
		{
			Type:    "github.merge",
			Summary: "Merges a pull request.",
			Where:   whereControlPlane,
			Keys: []core.Key{
				{Name: "pr", Kind: core.KindAny, Required: true, Templated: true, Meaning: "the pull request, `org/repo#N`, `#N` or a number; a bare number uses `workspace.repo`"},
				{Name: "method", Kind: core.KindString, Templated: true, Default: "the manifest's merge, then squash", Meaning: "the merge method, `squash`, `merge` or `rebase`"},
			},
			Ports:   donePorts("the pull request is merged or was already merged", "GitHub refused the merge"),
			Outputs: []core.Field{errorField()},
			Prose:   prose("github.merge"),
		},
		{
			Type:    "github.workflow_dispatch",
			Summary: "Starts a GitHub workflow (`workflow_dispatch`) in a repository and outputs the GitHub workflow run it started. It does not wait for the GitHub workflow run to end.",
			Where:   whereControlPlane,
			Keys: []core.Key{
				{Name: "repo", Kind: core.KindString, Required: true, Templated: true, Meaning: "the repository; it must match `plugins.github.repos`"},
				{Name: "workflow", Kind: core.KindAny, Required: true, Templated: true, Meaning: "the file name (`ci.yml`) or the numeric id of the GitHub workflow"},
				{Name: "ref", Kind: core.KindString, Templated: true, Default: "the default branch of the repository", Meaning: "the branch or tag to run at"},
				{Name: "inputs", Kind: core.KindMap, Templated: true, Meaning: "the inputs of the GitHub workflow; values are stringified"},
			},
			Ports: donePorts("the GitHub workflow run is started", "the dispatch was refused or the GitHub workflow run was not found"),
			Outputs: []core.Field{
				{Name: "repo", Type: "string", Meaning: "the repository"},
				{Name: "run_id", Type: "integer", Meaning: "the id of the GitHub workflow run"},
				{Name: "url", Type: "string", Meaning: "the URL of the GitHub workflow run"},
				errorField(),
			},
			Prose: prose("github.workflow_dispatch"),
		},
		{
			Type:    "github.workflow_run_logs",
			Summary: "Reads the logs of the jobs of a GitHub workflow run into node data. It reads runs started by `github.workflow_dispatch`, runs of a `github.pr_ci_failed` event and any run named by id.",
			Where:   whereControlPlane,
			Keys: []core.Key{
				{Name: "run", Kind: core.KindAny, Required: true, Templated: true, Meaning: "a GitHub workflow run URL (`https://<host>/<owner>/<repo>/actions/runs/<id>`) or a numeric id"},
				{Name: "repo", Kind: core.KindString, Templated: true, Meaning: "the repository, required when `run` is an id; with a URL it must be the repository of the URL; it must match `plugins.github.repos`"},
				{Name: "failed_only", Kind: core.KindBool, Templated: true, Default: "false", Meaning: "read only the jobs that ended in `failure` or `timed_out`"},
				{Name: "job", Kind: core.KindAny, Templated: true, Default: "every job", Meaning: "read only the job with this id or name"},
			},
			Ports: donePorts("the logs were read (possibly none, when no job matches)", "no such GitHub workflow run or expired logs (404), 403, a repository outside `plugins.github.repos` or a bad `run`"),
			Outputs: []core.Field{
				{Name: "logs", Type: "string", Meaning: "the logs of the jobs, at most 1 MiB"},
				{Name: "jobs", Type: "list", Meaning: "`{id, name, workflow, conclusion}` of the jobs in `logs`"},
				errorField(),
			},
			Prose: prose("github.workflow_run_logs"),
		},
	}
}

func prData(extra ...core.Field) []core.Field {
	return append([]core.Field{
		{Name: "repo", Type: "string", Meaning: "the repository, `org/name`"},
		{Name: "number", Type: "integer", Meaning: "the pull request number"},
		{Name: "pr", Type: "string", Meaning: "`org/name#12`"},
	}, extra...)
}

func issueData(extra ...core.Field) []core.Field {
	return append([]core.Field{
		{Name: "repo", Type: "string", Meaning: "the repository, `org/name`"},
		{Name: "number", Type: "integer", Meaning: "the issue number"},
		{Name: "issue", Type: "string", Meaning: "`org/name#3`"},
		{Name: "title", Type: "string", Meaning: "the issue title"},
		{Name: "description", Type: "string", Meaning: "the issue body"},
	}, extra...)
}

func eventDefs() []core.EventDef {
	label := core.Field{Name: "label", Type: "string", Meaning: "the label"}
	commentID := core.Field{Name: "comment_id", Type: "integer", Meaning: "the comment id"}
	body := core.Field{Name: "body", Type: "string", Meaning: "the comment text"}
	sha := core.Field{Name: "sha", Type: "string", Meaning: "the head commit"}
	def := func(typ, summary string, data []core.Field) core.EventDef {
		return core.EventDef{Type: typ, Summary: summary, Data: data, Prose: prose("events/" + typ)}
	}
	return []core.EventDef{
		def(EventLabelAdded, "A label appears on a pull request.", prData(label)),
		def(EventLabelRemoved, "A label is removed from a pull request.", prData(label)),
		def(EventReviewSubmitted, "A non-pending review is submitted on a pull request.", prData(
			core.Field{Name: "review_id", Type: "integer", Meaning: "the review id"},
			core.Field{Name: "state", Type: "string", Meaning: "`APPROVED`, `CHANGES_REQUESTED`, `COMMENTED`, ..."},
			core.Field{Name: "body", Type: "string", Meaning: "the review text"},
			core.Field{Name: "comments", Type: "list", Meaning: "`[{comment_id, in_reply_to_id, path, line, body}]`"},
		)),
		def(EventCommentAdded, "A new comment on a pull request.", prData(commentID, body)),
		def(EventMerged, "A pull request is merged.", prData()),
		def(EventClosed, "A pull request is closed without merging.", prData()),
		def(EventCIFailed, "CI of a pull request turned to failure, or is failure for a new head commit.", prData(sha,
			core.Field{Name: "failed", Type: "list", Meaning: "`[{workflow, conclusion, url}]` of the failed GitHub workflow runs"})),
		def(EventCIPassed, "CI of a pull request turned to success, or is success for a new head commit.", prData(sha)),
		def(EventConflicted, "An open pull request got a merge conflict with its base (`mergeable_state` `dirty`), once per head commit.", prData(sha)),
		def(EventIssueLabelAdded, "A label appears on an issue.", issueData(label)),
		def(EventIssueLabelRemoved, "A label is removed from an issue.", issueData(label)),
		def(EventIssueCommentAdded, "A new comment on an issue.", issueData(commentID, body)),
		def(EventIssueClosed, "An issue turns from open to closed.", issueData()),
		def(EventWorkflowRunCompleted, "An attempt of a GitHub workflow run completed, with any conclusion.", []core.Field{
			{Name: "repo", Type: "string", Meaning: "the repository, `org/name`"},
			{Name: "run_id", Type: "integer", Meaning: "the id of the GitHub workflow run"},
			{Name: "run_attempt", Type: "integer", Meaning: "the attempt"},
			{Name: "url", Type: "string", Meaning: "the URL of the GitHub workflow run"},
			{Name: "workflow", Type: "string", Meaning: "the name of the GitHub workflow"},
			{Name: "ref", Type: "string", Meaning: "the branch"},
			{Name: "head_sha", Type: "string", Meaning: "the head commit"},
			{Name: "conclusion", Type: "string", Meaning: "GitHub's conclusion of the attempt"},
		}),
	}
}

func definitions() core.Definitions {
	return core.Definitions{
		Nodes:  nodeDefList(),
		Events: eventDefs(),
		Tools: []core.ToolDef{{
			Name:    RunLogsTool,
			Summary: "Gives the agent the tool `workflow_run_logs`: the logs of the jobs of the GitHub workflow runs granted to it.",
			Params: []core.Key{
				{Name: "repo", Kind: core.KindString, Required: true, Meaning: "`owner/name` of the repository the GitHub workflow runs belong to"},
				{Name: "runs", Kind: core.KindAny, Meaning: "the granted GitHub workflow runs: URLs, ids, or objects with a `url` (the `failed` list of a `github.pr_ci_failed` event)"},
			},
			Proxies: []string{ActionsProxy},
			Prose:   prose("github.workflow-run-logs.tool"),
		}},
		Configs: []core.ConfigDef{{
			File:    "orc.yaml",
			Path:    "plugins.github",
			Summary: "The GitHub client, event source and git proxy of the control plane.",
			Struct:  PluginConfig{},
		}},
		Proxies: []core.ProxyDef{
			{Name: gitProxy, Summary: "Git fetch and push, downloads and the API and raw hosts of GitHub (`github.com`, `api.github.com`, `raw.githubusercontent.com`) through the control plane, with the plugin's token narrowed by the settings `read`, `push` and `permissions`; every job gets it for the workspace's own repositories."},
			{Name: ActionsProxy, Summary: "Read-only requests for the job logs of one repository (`repo`, inside `repos`); the tool `github.workflow-run-logs` uses it."},
		},
		Functions: []core.FunctionDef{{
			Name:    "github.token",
			Summary: "The token the plugin uses: the App installation token or the personal access token, refreshed on each call. With `repositories` or `permissions` it is an App installation token narrowed to them; a personal access token cannot be narrowed, so the call fails.",
			Args: []core.Field{
				{Name: "repositories", Type: "list of string, optional", Meaning: "bare names of repositories of the installation the token may reach (`api`, not `org/api`); an unknown one fails the call"},
				{Name: "permissions", Type: "object, optional", Meaning: "GitHub's permission map, such as `{contents: \"read\"}`; a permission the App does not have fails the call"},
			},
			Returns: "string",
		}},
		Prose: prose("github"),
	}
}
