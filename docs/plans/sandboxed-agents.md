# Plan: agents in isolated sandboxes

Working plan (2026-12-03). Each step is one or more commits, tests and lint
green, verified before the next. ARCHITECTURE.md §8 describes what exists.

## Rules (decided)

- Everything crosses the `core.Sandbox` interface (`Create`, `Listen`,
  `Exec`, `Destroy`); nothing reaches into a sandbox on the side.
- The agent runs inside the sandbox; the worker is only the ACP client and
  offers no client file system or terminal.
- All secrets live in the CP; a sandbox gets only short-lived tokens.
- Isolation is the driver's: `host` has none on purpose; `firecracker` is
  a microVM; a confining local driver comes later.
- The workspace lives inside the sandbox (no host mounts).
- Chats exist only on running workflow runs.
- No special cases: one mechanism per problem, migrate everything.

## Done

1. Egress tunnel (gRPC `EgressService`), CP proxies (HTTP APIs, git),
   worker gateway with a per-sandbox token, `host` and `firecracker`
   drivers, `orc sandbox run`, examples/sandbox.
2. Agents start through `Sandbox.Exec` (ACP over its stdio); egress is a
   driver decorator (now `worker.GatewayDriver`); per-job sandbox for
   agent/chat jobs.
3. `submit_result` through the sandbox's `orc` tool server (interim: per-job
   listener and key, replaced by step A).
4. Real `claude-agent-acp` on the `host` driver with a subscription token
   through egress: works end to end.
5. Chats only on running workflow runs.

## Next

### A. One access mechanism: grants, one proxies gateway

Done (A1):

- `worker.GatewayDriver` (`core.GatewaySandboxes`) replaces `EgressDriver`:
  one gateway per sandbox serves the proxies and the worker's own
  `orc` tool server with the same tokens.
- Tokens are grants: `GatewaySandbox.Grant(access)` returns a token, the
  proxies' URLs and the environment for the commands that use it;
  `Revoke` ends it. Access carries the job. Nothing is added to `Exec`
  behind the caller's back; the agent handler grants per job and passes
  the grant's `Env` to the agent. (A grant rather than a token minted
  inside `Exec`: the worker must know the token to put it in the ACP
  `McpServerHttp` headers.)
- `orc` tool server: the collector's MCP server over streamable HTTP
  (stateless), tools of the grant's job; the agent gets it as
  `McpServerHttp` with `Authorization: Bearer <token>`; the agent
  requires `mcpCapabilities.http`.
- Removed: `orc mcp-result`, the line protocol, per-job keys and
  listeners, `mcp_command`. fakeagent uses MCP over HTTP.
- Verified with the real `claude-agent-acp` on `host`: submit_result
  arrives through the HTTP MCP server.

Done (A2):

- `SandboxAccess.Push` (repository, branch) is the grant's scope; the
  gateway sends the access with every request through the tunnel
  (`RequestHead.job`, `push`); the CP enforces it.
- `GitUpstream`: receive-pack (and its `info/refs`) only with a push
  scope for the repository; the ref update pkt-lines are read from the
  body (passed on unchanged) and every ref must be a branch of the scope
  and of the CP-wide `push_branches` (since replaced by `plugins.github.delete_branches` and the proxy script) (names or `prefix/*`, no bare `*`;
  none: no pushes). Gzip bodies and push certificates are refused.
- Agent and chat grants are read only: an agent can no longer push
  through egress at all. Tested with real git (`TestSandboxGitThroughCP`).
- "Never the default branch" is by configuration: keep it out of
  `push_branches` (the CP does not look the default branch up).
- Push scopes get their first user in C: the worker's `git.push` and
  `git.rebase` then run in the sandbox with a grant for the workflow run's
  branches; until then the worker pushes from the host.

### B. Sandbox per workflow run (done)

- `worker.WorkflowRunSandboxes` (`core.WorkflowRunSandboxes`): created on the
  workflow run's first agent/chat job, shared by its jobs (a grant each),
  destroyed by `workspace.release`; after a release the workflow run gets
  none (`core.ErrReleased`).
- `SandboxDriver.Recover` at worker start destroys what an earlier process
  left (`host`: directories, its processes are not tracked;
  `firecracker`: `orc-sandbox-<id>` containers, disks, sockets of the
  directories under its root).
- Not yet: failing the jobs of a swept workflow run retryably. Until C it
  does not matter (the workspace is on the host; a new sandbox is as
  good); with C a swept sandbox loses the workflow run's workspace, so jobs
  must then fail with a retryable error and the workspace be re-cloned.
- A release the worker missed (offline) leaves the sandbox until restart.

### C. Workspace inside the sandbox (done)

- `WorkflowRunSandboxes.Exec(workflow run, access)` is a `core.Exec` of the
  workflow run's sandbox with a grant; `core.ReadFile`, `WriteFile`,
  `FileExists`, `MkdirAll`, `Symlink`, `WorkDir` are file operations as
  commands through it.
- `workspace.Git` keeps its clones and worktrees in the workflow run's
  sandbox (work directory from `pwd`: `repos/`, `work/`); release is the
  sandbox's destruction. Handlers (check, sync-base, rebase, push, the
  agent's rules and commit) run through the workflow run's sandbox; only
  `git.push` and the agent's commit get a push grant (the workspace's
  writable branches).
- `git_url` defaults to `https://github.com/{repo}.git`: clone, fetch and
  push go through the sandbox's git proxy and the CP
  (`TestDevGitThroughEgress`, push refused outside `push_branches`). The
  worker holds no git credentials.
- Chat snapshots are worktrees in the workflow run's sandbox.
- After a worker restart the swept workspace is cloned again on the next
  job (pushed work survives); jobs are not failed. Agent sessions kept
  inside a sandbox are lost with it (affinity lost on `continue`).

### D. Guest image and Firecracker end to end (done)

- Guest image (`images/firecracker/sandbox`): node, npm, ripgrep and
  `@agentclientprotocol/claude-agent-acp` (pinned, build arg
  `CLAUDE_AGENT_ACP_VERSION`; its SDK brings Claude Code's musl build).
  No orc binary inside.
- The real-agent test on `firecracker` (2026-12-04): the workflow run's
  microVM booted (about 3.4 s), the worker cloned `acme/demo` inside it
  through the git proxy, the CP and a local smart-HTTP server standing
  in for GitHub; Claude (subscription token through egress) wrote the
  file in `/root/work/acme__demo`; the worker committed and pushed
  `orc/hello` (receive-pack with the push grant, `push_branches:
  [orc/*]`); release destroyed the VM.
- Next, if boot time matters: snapshots of a ready VM. codex-acp and
  opencode in the image when their agents are wanted.

### E. Later

- Confining local driver (bubblewrap or Landlock): commands see only
  their sandbox's directory; Docker there is an open question (the host
  daemon is root-equivalent; rootless Docker?).
- Egress allowlists for the VM's own network (NAT exists for
  `docker pull`).
- Re-attaching sandboxes after a worker restart.
- Per-job labels on egress requests in CP logs (audit).
