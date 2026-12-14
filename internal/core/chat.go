package core

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Chat is a side conversation with the agent of one node run. It starts
// from a fork of the run's snapshot session (SnapshotSessionID, taken
// right after the run), so the workflow never sees it, and works in a
// read-only snapshot of the run's workspace.
type Chat struct {
	ID            string
	WorkflowRunID string
	Node          string
	Number        int
	// SourceJobID is the agent job of the node run.
	SourceJobID       string
	SnapshotSessionID string
	// SessionID is the chat's own session, set after its first turn.
	SessionID string
	Worker    string
	Agent     string
	// Workspace is the run's workspace, every repository read-only.
	Workspace WorkspaceRef
	CreatedBy string
	CreatedAt time.Time
	UpdatedAt time.Time
	Turns     []ChatTurn
}

// ChatTurn is one user message and the agent's answer (an agent.chat job).
type ChatTurn struct {
	JobID string
	Text  string
	// Number is the node run the turn was sent on (0 for turns stored before
	// it was recorded).
	Number int
	// Status is "" while the turn runs.
	Status     JobStatus
	Reply      string
	Error      string
	At         time.Time
	FinishedAt time.Time
}

// NodeChats returns the visible chats of list (most recently updated first):
// those with a message, the first of each node.
func NodeChats(list []Chat) []Chat {
	seen := map[string]bool{}
	var out []Chat
	for _, c := range list {
		if len(c.Turns) == 0 || seen[c.Node] {
			continue
		}
		seen[c.Node] = true
		out = append(out, c)
	}
	return out
}

// NodeChat returns the chat of node among list (most recently updated
// first): the first one with a message.
func NodeChat(list []Chat, node string) (Chat, bool) {
	for _, c := range NodeChats(list) {
		if c.Node == node {
			return c, true
		}
	}
	return Chat{}, false
}

// Running reports whether the last turn has not finished.
func (c Chat) Running() bool {
	return len(c.Turns) > 0 && c.Turns[len(c.Turns)-1].Status == ""
}

// chatJobPrefix starts the job IDs of chat turns.
const chatJobPrefix = "chat/"

// ChatJobID is the ID of turn n (1-based) of a chat: "chat/<chat>/<n>".
func ChatJobID(chatID string, n int) string {
	return fmt.Sprintf("%s%s/%d", chatJobPrefix, chatID, n)
}

// ChatOfJob returns the chat and turn of a chat job ID.
func ChatOfJob(jobID string) (string, int, bool) {
	rest, ok := strings.CutPrefix(jobID, chatJobPrefix)
	if !ok {
		return "", 0, false
	}
	i := strings.LastIndex(rest, "/")
	if i <= 0 {
		return "", 0, false
	}
	n, err := strconv.Atoi(rest[i+1:])
	if err != nil || n < 1 {
		return "", 0, false
	}
	return rest[:i], n, true
}

// ChatStore keeps chats with their turns.
type ChatStore interface {
	// Put creates or replaces a chat.
	Put(ctx context.Context, c Chat) error
	// Get returns ErrNotFound for an unknown chat.
	Get(ctx context.Context, id string) (Chat, error)
	// List returns the chats of a workflow run ("" for every chat), most
	// recently updated first.
	List(ctx context.Context, workflowRunID string) ([]Chat, error)
}

// Feedback is a worker's request to send a chat agent's text to the
// workflow of the chat (the send_to_workflow tool).
type Feedback struct {
	RequestID string
	JobID     string
	Text      string
}

// FeedbackReply answers a Feedback: Error when nothing was sent.
type FeedbackReply struct {
	RequestID string
	Message   string
	Error     string
}

// ChatFeedbackEvent is the event type a chat sends to its workflow.
const ChatFeedbackEvent = "chat.feedback"

// SendToWorkflowTool is the MCP tool a chat agent sends feedback with.
const SendToWorkflowTool = "send_to_workflow"
