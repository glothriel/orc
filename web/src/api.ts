// Types and fetch helpers of the read API (internal/cp/dto.go).

export type WorkflowRun = {
  id: string
  workflow: string
  workflow_hash: string
  parent_id?: string
  parent_node?: string
  key?: string
  subject: string
  // rendered from the workflow's title template; absent without one
  title?: string
  input?: Record<string, unknown>
  status: string
  output?: Record<string, unknown>
  error?: string
  created_at: string
  updated_at: string
  attention?: Attention
  // a finished root hidden from the default list (POST /api/workflow-runs/{id}/archive)
  archived?: boolean
  // the subject link (first subject linker); links also has output and child links
  subject_link?: WorkflowRunLink
  links?: WorkflowRunLink[]
  // tree mode (GET /api/workflow-runs?tree=1): map descendants, each with its own attention
  children?: WorkflowRun[]
  // descendants per attention state
  counts?: Partial<Record<AttentionState, number>>
}

export type AttentionState = 'working' | 'waiting' | 'blocked' | 'done' | 'failed'

export type PathStep = { workflow_run: string; node: string; key: string }

// Derived by the CP (internal/cp/attention.go).
export type Attention = {
  state: AttentionState
  reason?: string
  waiting_for?: string[]
  waiting_on?: { text: string; link?: { label: string; url: string; system: string; kind: string } }
  since?: string
  node?: string
  // the node's failed node run, when the state comes from a failure
  number?: number
  path?: PathStep[]
}

export type WorkflowRunLink = { label: string; url: string; system?: string; kind?: string }

export type State = {
  node: string
  steps: number
  nodeRuns: Record<string, number> | null
  budgets: Record<string, number> | null
  vars: Record<string, unknown> | null
  outputs: Record<string, Record<string, unknown>> | null
  ports: Record<string, string> | null
  // the workflow run took an interrupt: its interrupted route runs
  interrupted?: boolean
  // the event that caused the interrupt; absent for a manual one
  interrupted_by?: { type: string; subject: string; dedupe_key: string; actor: string }
  // the last failed node run, set while a wait after it blocks
  failure?: Failure | null
}

export type Failure = {
  node: string
  number: number
  port: string
  budget?: { name: string; max: number } | null
  error?: string
}

export type NodeRun = {
  node: string
  number: number
  status: string
  port?: string
  output?: Record<string, unknown>
  job_id?: string
  worker?: string
  error?: string
  // why the running node's job is not assigned to a worker yet
  waiting?: string
  started_at: string
  finished_at?: string
  links?: WorkflowRunLink[]
  effects?: { kind: string; label: string }[]
}

export type MapItem = {
  key: string
  needs: string[]
  group?: string
  child_id?: string
  attempt?: number
  status: string
  output?: Record<string, unknown>
  attention?: Attention
}

// AsyncChild is a child workflow run that an async node started, one per node run of the node.
export type AsyncChild = {
  node: string
  node_run: number
  child_id: string
  status: string
  error?: string
  output?: Record<string, unknown>
  created_at: string
  updated_at: string
  attention?: Attention
  inline: boolean
  // the job of the inner node of an inline child
  job_id?: string
}

export type MapExpansion = { node: string; run: string; items: MapItem[] }

export type DefNode = {
  id: string
  type: string
  ports: string[]
  budget?: string
  budget_max?: number
  attrs?: Record<string, unknown>
  sandbox?: { access?: Record<string, unknown> }
}

export type DefEdge = { from: string; port: string; to: string }

// defaults: the workflow's defaults; absent when it has none (on maps a port to a node)
export type Workflow = { name: string; hash: string; nodes: DefNode[]; edges: DefEdge[]; defaults?: { on?: Record<string, string> } }

export type WorkflowRunDetail = {
  workflow_run: WorkflowRun
  state: State | null
  workflow: Workflow
  node_runs: NodeRun[]
  maps: MapExpansion[]
  asyncs: AsyncChild[]
}

export type JobWorkspace = { repos: { repo: string; branch?: string; from?: string; read_only: boolean }[] }

export type JobEvent = { seq: number; kind: string; data: unknown; at: string }

export type WorkerInfo = {
  id: string
  version: string
  repos: string[]
  agents: string[]
  connected: boolean
  active_jobs: number
  last_seen: string
}

// Side chats (internal/cp/dto.go ChatView, ChatDetail).
export type ChatView = {
  id: string
  workflow_run_id: string
  node: string
  number: number
  worker: string
  created_by: string
  created_at: string
  updated_at: string
  turns: number
  status: string
  title: string
}

export type ChatTurn = {
  job_id: string
  text: string
  status: string
  reply?: string
  error?: string
  at: string
  finished_at?: string
  number?: number // the node run the turn was sent on; absent for old turns
}

export type ChatDetail = ChatView & {
  repos: string[]
  items: ChatTurn[]
  worker_connected: boolean
  accepts_feedback: boolean
  workflow_run_running: boolean
  moves_to?: number // the newer node run the next message moves the chat to
}

export type SendChatResponse = { chat_id: string; job_id: string }

export const enc = encodeURIComponent

export async function getJSON<T>(path: string, signal?: AbortSignal): Promise<T> {
  const res = await fetch(path, { signal, headers: { Accept: 'application/json' } })
  if (!res.ok) {
    let msg = `${res.status} ${res.statusText}`
    try {
      const body = (await res.json()) as { error?: string }
      if (body.error) msg = body.error
    } catch {
      // not JSON
    }
    throw new Error(msg)
  }
  return (await res.json()) as T
}

export async function postJSON<T>(path: string, body: unknown): Promise<T> {
  const res = await fetch(path, {
    method: 'POST',
    headers: { Accept: 'application/json', 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  })
  const data = (await res.json().catch(() => ({}))) as T & { error?: string }
  if (!res.ok) throw new Error(data.error || `${res.status} ${res.statusText}`)
  return data
}
