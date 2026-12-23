// Package grpctransport is the CP <-> worker transport on one bidirectional
// gRPC stream per worker: core.WorkerServer (Server) and core.CPClient (Client),
// with bearer-token authentication and heartbeat timeouts.
package grpctransport

import (
	"encoding/json"
	"fmt"
	"time"

	"orc/internal/core"
	pb "orc/internal/transport/grpc/orcv1"
)

func toPBJob(j core.Job) *pb.Job {
	return &pb.Job{
		Id: j.ID, WorkflowRunId: j.WorkflowRunID, SandboxRunId: j.SandboxRunID, Kind: j.Kind, Params: j.Params, Worker: j.Worker, Image: j.Image, ConcurrencyPool: j.ConcurrencyPool,
		CreatedAtUnixNano: j.CreatedAt.UnixNano(),
		Workspace:         toPBWorkspace(j.Workspace),
		SkillNames:        j.SkillNames,
		Skills:            toPBSkills(j.Skills),
		Caches:            j.Caches,
		Outcome:           string(j.Outcome),
	}
}

func toPBSkills(skills []core.Skill) []*pb.Skill {
	var out []*pb.Skill
	for _, s := range skills {
		out = append(out, &pb.Skill{Name: s.Name, Files: s.Files})
	}
	return out
}

func fromPBSkills(skills []*pb.Skill) []core.Skill {
	var out []core.Skill
	for _, s := range skills {
		out = append(out, core.Skill{Name: s.GetName(), Files: s.GetFiles()})
	}
	return out
}

func toPBWorkspace(ws core.WorkspaceRef) *pb.Workspace {
	out := &pb.Workspace{}
	for _, r := range ws.Repos {
		out.Repos = append(out.Repos, &pb.RepoRef{Repo: r.Repo, Branch: r.Branch, From: r.From, ReadOnly: r.ReadOnly, Snapshot: r.Snapshot, Manifest: r.Manifest})
	}
	return out
}

func fromPBWorkspace(ws *pb.Workspace) core.WorkspaceRef {
	var out core.WorkspaceRef
	for _, r := range ws.GetRepos() {
		out.Repos = append(out.Repos, core.RepoRef{Repo: r.GetRepo(), Branch: r.GetBranch(), From: r.GetFrom(), ReadOnly: r.GetReadOnly(), Snapshot: r.GetSnapshot(), Manifest: r.GetManifest()})
	}
	return out
}

func fromPBJob(j *pb.Job) core.Job {
	ws := j.GetWorkspace()
	job := core.Job{
		ID: j.GetId(), WorkflowRunID: j.GetWorkflowRunId(), SandboxRunID: j.GetSandboxRunId(), Kind: j.GetKind(), Params: j.GetParams(), Worker: j.GetWorker(), Image: j.GetImage(), ConcurrencyPool: j.GetConcurrencyPool(),
		Workspace: fromPBWorkspace(ws), SkillNames: j.GetSkillNames(), Skills: fromPBSkills(j.GetSkills()),
		Caches: j.GetCaches(), Outcome: core.WorkflowRunStatus(j.GetOutcome()),
	}
	if n := j.GetCreatedAtUnixNano(); n != 0 {
		job.CreatedAt = time.Unix(0, n).UTC()
	}
	return job
}

func toPBResponse(m core.CPMessage) (*pb.ConnectResponse, error) {
	switch {
	case m.Job != nil:
		return &pb.ConnectResponse{Msg: &pb.ConnectResponse_Job{Job: toPBJob(*m.Job)}}, nil
	case m.Cancel != "":
		return &pb.ConnectResponse{Msg: &pb.ConnectResponse_Cancel{Cancel: &pb.Cancel{JobId: m.Cancel}}}, nil
	case m.FeedbackReply != nil:
		f := m.FeedbackReply
		return &pb.ConnectResponse{Msg: &pb.ConnectResponse_FeedbackReply{FeedbackReply: &pb.FeedbackReply{
			RequestId: f.RequestID, Message: f.Message, Error: f.Error}}}, nil
	case len(m.DestroySandboxes) > 0:
		return &pb.ConnectResponse{Msg: &pb.ConnectResponse_DestroySandboxes{DestroySandboxes: &pb.DestroySandboxes{Sandboxes: m.DestroySandboxes}}}, nil
	}
	return nil, fmt.Errorf("empty CP message")
}

func fromPBResponse(r *pb.ConnectResponse) core.CPMessage {
	var m core.CPMessage
	if j := r.GetJob(); j != nil {
		job := fromPBJob(j)
		m.Job = &job
	}
	if c := r.GetCancel(); c != nil {
		m.Cancel = c.GetJobId()
	}
	if f := r.GetFeedbackReply(); f != nil {
		m.FeedbackReply = &core.FeedbackReply{RequestID: f.GetRequestId(), Message: f.GetMessage(), Error: f.GetError()}
	}
	if d := r.GetDestroySandboxes(); d != nil {
		m.DestroySandboxes = d.GetSandboxes()
	}
	return m
}

func toPBRequest(m core.WorkerMessage) (*pb.ConnectRequest, error) {
	switch {
	case m.Register != nil:
		r := m.Register
		return &pb.ConnectRequest{Msg: &pb.ConnectRequest_Register{Register: &pb.Register{
			WorkerId: r.ID, Version: r.Version, Repos: r.Repos, Agents: r.Agents, ActiveJobs: int32(r.ActiveJobs), Sandboxes: r.Sandboxes, Proxies: r.Proxies, Images: r.Images, ConcurrencyPools: r.ConcurrencyPools, Tools: toPBTools(r.Tools)}}}, nil //nolint:gosec // job counts are small
	case m.Accepted != "":
		return &pb.ConnectRequest{Msg: &pb.ConnectRequest_Accepted{Accepted: &pb.Accepted{JobId: m.Accepted}}}, nil
	case m.Event != nil:
		e := m.Event
		return &pb.ConnectRequest{Msg: &pb.ConnectRequest_Event{Event: &pb.JobEvent{
			JobId: e.JobID, Seq: e.Seq, Kind: e.Kind, Data: e.Data, AtUnixNano: e.At.UnixNano()}}}, nil
	case m.Result != nil:
		out, err := json.Marshal(m.Result.Result.Output)
		if err != nil {
			return nil, fmt.Errorf("encode output: %w", err)
		}
		r := m.Result.Result
		return &pb.ConnectRequest{Msg: &pb.ConnectRequest_Result{Result: &pb.JobResult{
			JobId: m.Result.JobID, Status: string(r.Status), Port: r.Port, Output: out, Error: r.Error}}}, nil
	case m.Heartbeat != nil:
		return &pb.ConnectRequest{Msg: &pb.ConnectRequest_Heartbeat{Heartbeat: &pb.Heartbeat{ActiveJobs: int32(m.Heartbeat.ActiveJobs)}}}, nil //nolint:gosec // job counts are small
	case m.Feedback != nil:
		f := m.Feedback
		return &pb.ConnectRequest{Msg: &pb.ConnectRequest_Feedback{Feedback: &pb.Feedback{RequestId: f.RequestID, JobId: f.JobID, Text: f.Text}}}, nil
	}
	return nil, fmt.Errorf("empty worker message")
}

func fromPBRequest(r *pb.ConnectRequest) (core.WorkerMessage, error) {
	var m core.WorkerMessage
	switch {
	case r.GetRegister() != nil:
		g := r.GetRegister()
		m.Register = &core.WorkerInfo{ID: g.GetWorkerId(), Version: g.GetVersion(), Repos: g.GetRepos(), Agents: g.GetAgents(), ActiveJobs: int(g.GetActiveJobs()), Sandboxes: g.GetSandboxes(), Proxies: g.GetProxies(), Images: g.GetImages(), ConcurrencyPools: g.GetConcurrencyPools(), Tools: fromPBTools(g.GetTools())}
	case r.GetAccepted() != nil:
		m.Accepted = r.GetAccepted().GetJobId()
	case r.GetEvent() != nil:
		e := r.GetEvent()
		m.Event = &core.JobEvent{JobID: e.GetJobId(), Seq: e.GetSeq(), Kind: e.GetKind(), Data: e.GetData(), At: time.Unix(0, e.GetAtUnixNano()).UTC()}
	case r.GetResult() != nil:
		res := r.GetResult()
		var out map[string]any
		if len(res.GetOutput()) > 0 {
			if err := json.Unmarshal(res.GetOutput(), &out); err != nil {
				return m, fmt.Errorf("decode output: %w", err)
			}
		}
		m.Result = &core.JobMessageResult{JobID: res.GetJobId(), Result: core.JobResult{
			Status: core.JobStatus(res.GetStatus()), Port: res.GetPort(), Output: out, Error: res.GetError()}}
	case r.GetHeartbeat() != nil:
		m.Heartbeat = &core.Heartbeat{ActiveJobs: int(r.GetHeartbeat().GetActiveJobs())}
	case r.GetFeedback() != nil:
		f := r.GetFeedback()
		m.Feedback = &core.Feedback{RequestID: f.GetRequestId(), JobID: f.GetJobId(), Text: f.GetText()}
	}
	return m, nil
}

func toPBTools(tools map[string][]string) map[string]*pb.ToolProxies {
	if len(tools) == 0 {
		return nil
	}
	out := make(map[string]*pb.ToolProxies, len(tools))
	for name, proxies := range tools {
		out[name] = &pb.ToolProxies{Proxies: proxies}
	}
	return out
}

func fromPBTools(tools map[string]*pb.ToolProxies) map[string][]string {
	if len(tools) == 0 {
		return nil
	}
	out := make(map[string][]string, len(tools))
	for name, t := range tools {
		out[name] = t.GetProxies()
	}
	return out
}
