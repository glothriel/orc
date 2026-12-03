# Plan: agents in isolated sandboxes

Working plan (2026-12-03). Each step is one or more commits, tests and lint
green, verified before the next. ARCHITECTURE.md §8 describes what exists.

## Rules (decided)

- Everything crosses the `core.Sandbox` interface (`Create`, `Listen`,
  `Exec`, `Destroy`); nothing reaches into a sandbox on the side.
- The agent runs inside the sandbox; the edge is only the ACP client and
  offers no client file system or terminal.
- All secrets live in the CP; a sandbox gets only short-lived tokens.
- Isolation is the driver's: `host` has none on purpose; `firecracker` is
  a microVM; a confining local driver comes later.
- The workspace lives inside the sandbox (no host mounts).
- Chats exist only on running instances.
- No special cases: one mechanism per problem, migrate everything.

## Done

1. Egress tunnel (gRPC `EgressService`), CP upstreams (HTTP APIs, git),
   edge gateway with a per-sandbox token, `host` and `firecracker`
   drivers, `orc sandbox run`, examples/sandbox.
2. Agents start through `Sandbox.Exec` (ACP over its stdio); egress is a
   driver decorator (now `edge.ServiceDriver`); per-job sandbox for
   agent/chat jobs.
3. `submit_result` through the sandbox's `orc` service (interim: per-job
   listener and key, replaced by step A).
4. Real `claude-agent-acp` on the `host` driver with a subscription token
   through egress: works end to end.
5. Chats only on running instances.

## Next

### A. One access mechanism: grants, one services gateway

Done (A1):

- `edge.ServiceDriver` (`core.ServiceSandboxes`) replaces `EgressDriver`:
  one gateway per sandbox serves the egress services and the edge's own
  `orc` service with the same tokens.
- Tokens are grants: `ServiceSandbox.Grant(access)` returns a token, the
  services' URLs and the environment for the commands that use it;
  `Revoke` ends it. Access carries the job. Nothing is added to `Exec`
  behind the caller's back; the agent handler grants per job and passes
  the grant's `Env` to the agent. (A grant rather than a token minted
  inside `Exec`: the edge must know the token to put it in the ACP
  `McpServerHttp` headers.)
- `orc` service: the collector's MCP server over streamable HTTP
  (stateless), tools of the grant's job; the agent gets it as
  `McpServerHttp` with `Authorization: Bearer <token>`; the runner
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
  and of the CP-wide `push_branches` (names or `prefix/*`, no bare `*`;
  none: no pushes). Gzip bodies and push certificates are refused.
- Agent and chat grants are read only: an agent can no longer push
  through egress at all. Tested with real git (`TestSandboxGitThroughCP`).
- "Never the default branch" is by configuration: keep it out of
  `push_branches` (the CP does not look the default branch up).
- Push scopes get their first user in C: the edge's `git.push` and
  `git.rebase` then run in the sandbox with a grant for the instance's
  branches; until then the edge pushes from the host.

### B. Sandbox per instance (done)

- `edge.InstanceSandboxes` (`core.InstanceSandboxes`): created on the
  instance's first agent/chat job, shared by its jobs (a grant each),
  destroyed by `workspace.release`; after a release the instance gets
  none (`core.ErrReleased`).
- `SandboxDriver.Sweep` at edge start destroys what an earlier process
  left (`host`: directories, its processes are not tracked;
  `firecracker`: `orc-sandbox-<id>` containers, disks, sockets of the
  directories under its root).
- Not yet: failing the jobs of a swept instance retryably. Until C it
  does not matter (the workspace is on the host; a new sandbox is as
  good); with C a swept sandbox loses the instance's workspace, so jobs
  must then fail with a retryable error and the workspace be re-cloned.
- A release the edge missed (offline) leaves the sandbox until restart.

### C. Workspace inside the sandbox

- `workspace.Git` and the git/check handlers run through a `core.Exec`
  built on the instance sandbox's `Sandbox.Exec`; the ~15 host file
  operations (read manifest, rules, symlinks of views, remove, result
  files) become commands in the sandbox.
- Clones go through the egress `git` service (CP credentials, allowed
  repositories); each sandbox has its own clones (no shared bare cache).
- Chat snapshots are worktrees inside the instance's sandbox.
- Things the edge itself keeps (job result cache) stay on the host.
- The edge then holds no git credentials at all (today it clones and
  pushes on the host with `git_url` and the host's SSH key or credential
  helper).

### D. Guest image and Firecracker end to end

- Guest image: node + claude-agent-acp (later codex-acp, opencode);
  no orc binary needed after A.
- The same real-agent test as step 4, on `firecracker`.
- Boot time per instance; snapshots of a ready VM if it matters.

### E. Later

- Confining local driver (bubblewrap or Landlock): commands see only
  their sandbox's directory; Docker there is an open question (the host
  daemon is root-equivalent; rootless Docker?).
- Egress allowlists for the VM's own network (NAT exists for
  `docker pull`).
- Re-attaching sandboxes after an edge restart.
- Per-job labels on egress requests in CP logs (audit).
