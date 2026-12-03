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
2. Agents start through `Sandbox.Exec` (ACP over its stdio); egress is the
   `edge.EgressDriver` decorator; per-job sandbox for agent/chat jobs.
3. `submit_result` through the sandbox's `orc` service (interim: per-job
   listener and key, replaced by step A).
4. Real `claude-agent-acp` on the `host` driver with a subscription token
   through egress: works end to end.
5. Chats only on running instances.

## Next

### A. One access mechanism: token per Exec, one services gateway

- The decorator (rename `EgressDriver` → services gateway driver) issues
  a fresh token per `Sandbox.Exec`, revoked when the command ends; the
  token carries a label (job ID) given in `SandboxExec`.
- One gateway per sandbox serves every service with that token:
  egress services tunnelled to the CP, and the local `orc` service (MCP
  over streamable HTTP, served by the edge).
- The agent gets the MCP server as ACP `McpServerHttp` with
  `Authorization: Bearer <token>`; the token says which job it is.
  Verified in source: claude-agent-acp, codex-acp
  (`@agentclientprotocol/codex-acp`) and opencode advertise
  `mcpCapabilities.http` and pass headers; streamable HTTP only; resend
  `mcpServers` on load/resume; unique server name (Codex skips names in
  its own config).
- Token scopes: the edge gives each Exec a scope. Agent and chat Execs:
  git read only (clone, fetch). The edge's own git commands (`git.push`,
  `git.rebase` nodes): push only to the instance's branches. The gateway
  adds the scope to the tunnelled request (the edge is trusted, the
  sandbox is not; sandbox tokens never reach the CP).
- The CP enforces: `git-receive-pack` (and its `info/refs`) only with a
  push scope; it reads the ref update commands at the start of the
  receive-pack body (pkt-lines `old new refs/heads/X`) and refuses refs
  outside the scope. Plus a CP-wide rule independent of edges (never the
  default branch; only configured prefixes such as `bot/*`).
- Why both: today the agent can push to any branch of an allowed
  repository (the git service is in every Exec's environment and the CP
  allows receive-pack). A token stolen inside the sandbox (from a
  short-lived push command's environment) can push only to the
  instance's own branch.
- The runner requires `mcpCapabilities.http` (clear error otherwise).
- Removed: `orc mcp-result`, the collector's line protocol, per-job keys
  and listeners, the `orc` binary inside sandboxes, `mcp_command`.
- fakeagent connects to MCP over HTTP.

### B. Sandbox per instance

- An edge component owns the sandbox of each instance: created on the
  instance's first job, destroyed by `workspace.release`.
- At edge start, orphaned sandboxes are destroyed (drivers list theirs;
  firecracker: `orc-sandbox-*` containers); their instances' jobs fail
  with a retryable error. Re-attaching is a possible later step.
- Agent and chat jobs use the instance's sandbox (no per-job sandbox).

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
