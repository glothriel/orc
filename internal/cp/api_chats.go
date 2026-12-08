package cp

import (
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strings"

	"orc/internal/core"
)

// OpenChatRequest is the body of POST /api/workflow-runs/{id}/chats.
type OpenChatRequest struct {
	Node   string `json:"node"`
	Number int    `json:"number"`
}

// SendChatRequest is the body of POST /api/chats/{id}/messages.
type SendChatRequest struct {
	Text string `json:"text"`
}

// SendChatResponse names the job of the turn (its transcript streams on
// /api/jobs/{job_id}/stream).
type SendChatResponse struct {
	JobID string `json:"job_id"`
}

func (a *API) openChat(w http.ResponseWriter, r *http.Request) {
	var req OpenChatRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil || req.Node == "" || req.Number < 1 {
		writeError(w, http.StatusBadRequest, "expected {node, number}")
		return
	}
	user, _, _ := r.BasicAuth()
	c, err := a.d.Chats.Open(r.Context(), r.PathValue("id"), req.Node, req.Number, user)
	if a.chatError(w, "open chat", err) {
		return
	}
	a.writeChat(w, r, http.StatusCreated, c)
}

func (a *API) listChats(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	ids := []string{id}
	if id != "" && r.URL.Query().Get("tree") != "" {
		runs, ok := a.runTree(w, r, id)
		if !ok {
			return
		}
		ids = ids[:0]
		for _, run := range runs {
			ids = append(ids, run.ID)
		}
	}
	var list []core.Chat
	for _, wr := range ids {
		cs, err := a.d.Chats.List(r.Context(), wr)
		if err != nil {
			a.internal(w, "list chats", err)
			return
		}
		list = append(list, cs...)
	}
	if len(ids) > 1 {
		sort.SliceStable(list, func(i, j int) bool { return list[i].UpdatedAt.After(list[j].UpdatedAt) })
	}
	out := make([]ChatView, 0, len(list))
	for _, c := range list {
		out = append(out, chatSummary(c))
	}
	writeJSON(w, http.StatusOK, out)
}

// runTree returns the workflow run id and its descendants (the run first);
// false when the response is written.
func (a *API) runTree(w http.ResponseWriter, r *http.Request, id string) ([]core.WorkflowRun, bool) {
	root, err := a.d.WorkflowRuns.Get(r.Context(), id)
	if errors.Is(err, core.ErrNotFound) {
		writeError(w, http.StatusNotFound, err.Error())
		return nil, false
	}
	if err != nil {
		a.internal(w, "get workflow run", err)
		return nil, false
	}
	kids, err := a.descendants(r.Context(), []core.WorkflowRun{root})
	if err != nil {
		a.internal(w, "list descendants", err)
		return nil, false
	}
	runs := []core.WorkflowRun{root}
	for i := 0; i < len(runs); i++ {
		runs = append(runs, kids[runs[i].ID]...)
	}
	return runs, true
}

// chatTargets lists the node runs of running workflow runs of the tree that
// a chat can be started on now.
func (a *API) chatTargets(w http.ResponseWriter, r *http.Request) {
	runs, ok := a.runTree(w, r, r.PathValue("id"))
	if !ok {
		return
	}
	out := []ChatTargetView{}
	for _, run := range runs {
		if run.Status != core.WorkflowRunRunning || run.Archived {
			continue
		}
		targets, err := a.d.Chats.Targets(r.Context(), run.ID)
		if err != nil {
			a.internal(w, "chat targets", err)
			return
		}
		for _, t := range targets {
			out = append(out, ChatTargetView{WorkflowRunID: run.ID, Node: t.NodeID, Number: t.Number, Subject: run.Subject})
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (a *API) getChat(w http.ResponseWriter, r *http.Request) {
	c, err := a.d.Chats.Get(r.Context(), r.PathValue("chat"))
	if a.chatError(w, "get chat", err) {
		return
	}
	a.writeChat(w, r, http.StatusOK, c)
}

func (a *API) writeChat(w http.ResponseWriter, r *http.Request, status int, c core.Chat) {
	accepts, err := a.d.Chats.AcceptsFeedback(r.Context(), c)
	if err != nil {
		a.internal(w, "chat feedback", err)
		return
	}
	inst, err := a.d.WorkflowRuns.Get(r.Context(), c.WorkflowRunID)
	if err != nil {
		a.internal(w, "chat workflow run", err)
		return
	}
	d := chatDetail(c, a.d.Chats.EdgeConnected(c), accepts)
	d.WorkflowRunRunning = inst.Status == core.WorkflowRunRunning
	writeJSON(w, status, d)
}

func (a *API) sendChat(w http.ResponseWriter, r *http.Request) {
	var req SendChatRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil || strings.TrimSpace(req.Text) == "" {
		writeError(w, http.StatusBadRequest, "expected {text}")
		return
	}
	jobID, err := a.d.Chats.Send(r.Context(), r.PathValue("chat"), req.Text)
	if a.chatError(w, "send chat message", err) {
		return
	}
	writeJSON(w, http.StatusAccepted, SendChatResponse{JobID: jobID})
}

// chatError writes the error of a chat call; false when err is nil.
func (a *API) chatError(w http.ResponseWriter, what string, err error) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, core.ErrNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, core.ErrInvalidInput):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, ErrChatBusy), errors.Is(err, core.ErrNotConnected):
		writeError(w, http.StatusConflict, err.Error())
	default:
		a.internal(w, what, err)
	}
	return true
}

// streamChats streams every chat change (chat lists).
func (a *API) streamChats(w http.ResponseWriter, r *http.Request) {
	a.streamTopic(w, r, ChatsTopic)
}

// streamChat streams the changes of one chat.
func (a *API) streamChat(w http.ResponseWriter, r *http.Request) {
	a.streamTopic(w, r, ChatTopic(r.PathValue("chat")))
}

func (a *API) streamTopic(w http.ResponseWriter, r *http.Request, topic string) {
	ch, cancel := a.d.Broadcaster.Subscribe(topic)
	defer cancel()
	s, ok := newSSE(w)
	if !ok {
		return
	}
	a.pump(r, s, ch, nil)
}
