// Typed fixtures of the mock backend. A change of ../api types that makes one
// stale fails `npx tsc -b`.
import type {
  Attention,
  ChatDetail,
  ChatTarget,
  ChatView,
  DefEdge,
  DefNode,
  EdgeInfo,
  JobEvent,
  JobWorkspace,
  MapExpansion,
  NodeRun,
  State,
  Workflow,
  WorkflowRun,
  WorkflowRunDetail,
} from '../api.ts'

const ago = (min: number) => new Date(Date.now() - min * 60_000).toISOString()

const nodes: DefNode[] = [
  { id: 'plan', type: 'agent', ports: ['next', 'failed'], attrs: { capabilities: { 'github.ci-logs': {} } }, sandbox: { egress: { anthropic: {}, github: { read: ['glothriel/orc'] } } } },
  { id: 'tasks', type: 'map', ports: ['next', 'failed'] },
  { id: 'develop', type: 'agent', ports: ['next', 'failed'], attrs: { capabilities: { 'github.ci-logs': {}, 'jira.comment': {} } }, sandbox: { egress: { anthropic: {}, github: { read: ['glothriel/other'], push: [{ repo: 'glothriel/orc', branch: 'orc/issue-{{ .number }}' }] }, 'oci-ghcr': {} } } },
  { id: 'check', type: 'shell', ports: ['pass', 'fail', 'exhausted'], budget: 'rework', budget_max: 3 },
  { id: 'wait_review', type: 'wait', ports: ['next'] },
  { id: 'finish', type: 'end', ports: [] },
]
const edges: DefEdge[] = [
  { from: 'plan', port: 'next', to: 'tasks' },
  { from: 'tasks', port: 'next', to: 'develop' },
  { from: 'develop', port: 'next', to: 'check' },
  { from: 'check', port: 'pass', to: 'wait_review' },
  { from: 'check', port: 'fail', to: 'develop' },
  { from: 'check', port: 'exhausted', to: 'finish' },
  { from: 'wait_review', port: 'next', to: 'finish' },
]
export const workflow: Workflow = { name: 'feature', hash: 'h-feature-1', nodes, edges }

type Fixture = {
  run: WorkflowRun
  state: State | null
  node_runs: NodeRun[]
  maps: MapExpansion[]
}

const REPOS: JobWorkspace['repos'] = [
  { repo: 'glothriel/orc', branch: 'orc/issue-101', from: 'master', read_only: false },
  { repo: 'glothriel/other', branch: 'main', read_only: true },
]
const nr = (node: string, number: number, status: string, started: number, extra: Partial<NodeRun> = {}): NodeRun => ({
  node,
  number,
  status,
  started_at: ago(started),
  finished_at: status === 'running' ? undefined : ago(started - 3),
  ...extra,
})

const st = (node: string, extra: Partial<State> = {}): State => ({
  node,
  steps: 4,
  nodeRuns: null,
  budgets: { rework: 0 },
  vars: null,
  outputs: null,
  ports: null,
  ...extra,
})

const run = (id: string, subject: string, status: string, attention: Attention, extra: Partial<WorkflowRun> = {}): WorkflowRun => ({
  id,
  workflow: 'feature',
  workflow_hash: workflow.hash,
  subject,
  title: `Implement ${subject}`,
  status,
  created_at: ago(120),
  updated_at: ago(2),
  attention,
  ...extra,
})

const fixtures: Fixture[] = [
  {
    run: run('wr-working', 'glothriel/orc#101', 'running', { state: 'working', reason: 'agent develop#2 is running', node: 'develop', since: ago(6) }, {
      subject_link: { label: 'glothriel/orc#101', url: 'https://github.com/glothriel/orc/issues/101', system: 'github', kind: 'issue' },
      links: [{ label: 'glothriel/orc#101', url: 'https://github.com/glothriel/orc/issues/101', system: 'github', kind: 'issue' }],
    }),
    state: st('develop'),
    node_runs: [
      nr('plan', 1, 'done', 60, { port: 'next', job_id: 'job-plan', edge: 'edge-1' }),
      nr('tasks', 1, 'done', 50, { port: 'next' }),
      nr('develop', 1, 'done', 30, { port: 'next', job_id: 'job-develop-1', edge: 'edge-1', output: { chat_session_id: 'sess-d1' } }),
      nr('check', 1, 'done', 20, { port: 'fail', job_id: 'job-check' }),
      nr('develop', 2, 'running', 6, { job_id: 'job-develop', edge: 'edge-1', output: { chat_session_id: 'sess-d2' }, effects: [{ kind: 'commit', label: 'T1: add the list' }, { kind: 'issue', label: 'Comment added to jira:ORC-12' }] }),
    ],
    maps: [
      {
        node: 'tasks',
        run: 'wr-working',
        items: [
          { key: 'T1', needs: [], status: 'running', child_id: 'wr-working.T1', attention: { state: 'working', node: 'develop' } },
          { key: 'T2', needs: ['T1'], status: 'pending' },
        ],
      },
    ],
  },
  {
    run: run('wr-working.T1', 'T1: the list', 'running', { state: 'working', node: 'tasks', since: ago(5) }, {
      parent_id: 'wr-working',
      parent_node: 'tasks',
      key: 'T1',
      subject_link: { label: 'ORC-12', url: 'https://example.atlassian.net/browse/ORC-12', system: 'jira', kind: 'issue' },
    }),
    state: st('tasks'),
    node_runs: [nr('tasks', 1, 'running', 5)],
    maps: [
      {
        node: 'tasks',
        run: 'wr-working.T1',
        items: [{ key: 'T1.a', needs: [], status: 'running', child_id: 'wr-working.T1.a', attention: { state: 'working', node: 'develop' } }],
      },
    ],
  },
  {
    run: run('wr-working.T1.a', 'T1.a: the table', 'running', { state: 'working', node: 'develop', since: ago(4) }, {
      parent_id: 'wr-working.T1',
      parent_node: 'tasks',
      key: 'T1.a',
    }),
    state: st('develop'),
    node_runs: [nr('develop', 1, 'running', 4, { job_id: 'job-child', edge: 'edge-1' })],
    maps: [],
  },
  {
    run: run('wr-waiting', 'glothriel/orc#102', 'running', {
      state: 'waiting',
      reason: 'waiting for a review',
      node: 'wait_review',
      waiting_for: ['github:pull_request_review'],
      waiting_on: { text: 'a review of the pull request', link: { label: 'PR #210', url: 'https://github.com/glothriel/orc/pull/210', system: 'github', kind: 'pull_request' } },
      since: ago(30),
    }, { subject_link: { label: 'Slack thread #dev', url: 'https://example.slack.com/archives/C1/p1', system: 'slack', kind: 'thread' } }),
    state: st('wait_review'),
    node_runs: [nr('develop', 1, 'done', 90, { port: 'next', job_id: 'job-develop', edge: 'edge-1' }), nr('check', 1, 'done', 70, { port: 'pass' }), nr('wait_review', 1, 'running', 30)],
    maps: [],
  },
  {
    run: run('wr-blocked', 'glothriel/orc#103', 'running', {
      state: 'blocked',
      reason: 'the agent asked a question',
      node: 'develop',
      since: ago(45),
    }, { subject_link: { label: 'ORC-13', url: 'https://example.atlassian.net/browse/ORC-13', system: 'jira', kind: 'issue' } }),
    state: st('develop', { failure: { node: 'develop', number: 1, port: 'failed', error: 'the agent needs a decision' } }),
    node_runs: [nr('develop', 1, 'failed', 60, { port: 'failed', error: 'the agent needs a decision', job_id: 'job-bare', edge: 'edge-1' })],
    maps: [],
  },
  {
    run: run('wr-failed', 'glothriel/orc#104', 'failed', { state: 'failed', reason: 'edge lost', node: 'develop', number: 1, since: ago(200) }, {
      error: 'edge lost',
    }),
    state: st('develop', { failure: { node: 'develop', number: 1, port: 'failed', error: 'edge lost' } }),
    node_runs: [nr('develop', 1, 'failed', 210, { port: 'failed', error: 'edge lost', job_id: 'job-nogrant' })],
    maps: [],
  },
  {
    run: run('wr-done', 'glothriel/orc#105', 'done', { state: 'done', since: ago(300) }, {
      output: { pull_request: 'https://github.com/glothriel/orc/pull/211' },
      subject_link: { label: 'glothriel/orc#105', url: 'https://github.com/glothriel/orc/issues/105', system: 'github', kind: 'issue' },
      links: [{ label: 'glothriel/orc#105', url: 'https://github.com/glothriel/orc/issues/105', system: 'github', kind: 'issue' }, { label: 'PR #211', url: 'https://github.com/glothriel/orc/pull/211', system: 'github', kind: 'pull_request' }, { label: 'ORC-14', url: 'https://example.atlassian.net/browse/ORC-14', system: 'jira', kind: 'issue' }],
    }),
    state: st('finish', { budgets: { rework: 1 } }),
    node_runs: [
      nr('develop', 1, 'done', 360, { port: 'next', job_id: 'job-develop', edge: 'edge-1' }),
      nr('check', 1, 'done', 340, { port: 'pass', job_id: 'job-check', edge: 'edge-1' }),
      nr('wait_review', 1, 'done', 330, { port: 'next' }),
      nr('finish', 1, 'done', 301),
    ],
    maps: [],
  },
  {
    run: run('wr-exhausted', 'glothriel/orc#106', 'failed', { state: 'failed', reason: 'budget rework is spent', node: 'check', number: 3, since: ago(80) }, {
      error: 'checks still fail',
    }),
    state: st('finish', {
      budgets: { rework: 3 },
      failure: { node: 'check', number: 3, port: 'exhausted', budget: { name: 'rework', max: 3 }, error: 'checks still fail' },
    }),
    node_runs: [
      nr('develop', 1, 'done', 200, { port: 'next', job_id: 'job-develop', edge: 'edge-1' }),
      nr('check', 1, 'failed', 190, { port: 'fail', error: 'go test failed' }),
      nr('develop', 2, 'done', 180, { port: 'next', job_id: 'job-develop', edge: 'edge-1' }),
      nr('check', 2, 'failed', 170, { port: 'fail', error: 'go test failed' }),
      nr('develop', 3, 'done', 160, { port: 'next', job_id: 'job-develop', edge: 'edge-1' }),
      nr('check', 3, 'failed', 150, { port: 'exhausted', error: 'go test failed' }),
      nr('finish', 1, 'done', 81),
    ],
    maps: [],
  },
]

// older finished roots, so that the list has more than one page
const doneFixture = fixtures.find((f) => f.run.id === 'wr-done')!
for (let n = 0; n < 25; n++) {
  const id = `wr-old-${n + 1}`
  fixtures.push({
    ...doneFixture,
    run: {
      ...doneFixture.run,
      id,
      subject: `glothriel/orc#${80 + n}`,
      subject_link: undefined,
      links: undefined,
      created_at: ago(2000 + n * 60),
      updated_at: ago(1900 + n * 60),
    },
  })
}

const byId = (id: string) => fixtures.find((f) => f.run.id === id)

export function runDetail(id: string): WorkflowRunDetail | undefined {
  const f = byId(id)
  return f && { workflow_run: f.run, state: f.state, workflow, node_runs: f.node_runs, maps: f.maps }
}

// the list in tree mode: roots with their descendants nested
export function runTree(archived: boolean): WorkflowRun[] {
  const nest = (r: WorkflowRun): WorkflowRun => {
    const kids = fixtures.filter((f) => f.run.parent_id === r.id).map((f) => nest(f.run))
    if (kids.length === 0) return r
    const counts: WorkflowRun['counts'] = {}
    const all = (c: WorkflowRun): WorkflowRun[] => [c, ...(c.children ?? []).flatMap(all)]
    for (const d of kids.flatMap(all)) {
      const s = d.attention?.state
      if (s) counts[s] = (counts[s] ?? 0) + 1
    }
    return { ...r, children: kids, counts }
  }
  return fixtures
    .filter((f) => !f.run.parent_id && !!f.run.archived === archived)
    .map((f) => nest(f.run))
}

export function runExists(id: string): boolean {
  return !!byId(id)
}

const turn = (n: number, text: string, reply: string, number?: number, min = 20) => ({
  job_id: `job-chat-${n}`, text, status: 'done', reply, at: ago(min), finished_at: ago(min - 1), number,
})
const base = { edge: 'edge-1', created_by: 'alice', repos: ['glothriel/orc'], edge_connected: true, accepts_feedback: true, workflow_run_running: true, status: 'idle' }

// one chat per node: chat-1 stands behind a newer node run (develop#2), chat-2
// answers in a child workflow run, chat-3 stands on the newest node run
export const chats: ChatDetail[] = [
  {
    ...base, id: 'chat-1', workflow_run_id: 'wr-working', node: 'develop', number: 1, created_at: ago(40), updated_at: ago(10), turns: 2,
    title: 'Why is the list sorted by date?', moves_to: 2,
    items: [
      turn(1, 'Why is the list sorted by date?', 'Newest change first, so a workflow run that needs you stays on top.', 1, 40),
      turn(2, 'Send that to the workflow.', 'Sent.', 1, 11),
    ],
  },
  {
    ...base, id: 'chat-2', workflow_run_id: 'wr-working.T1.a', node: 'develop', number: 1, created_by: 'bob', created_at: ago(8), updated_at: ago(1), turns: 1,
    status: 'answering', title: 'What does the table show?', accepts_feedback: false,
    items: [{ job_id: 'job-chat-3', text: 'What does the table show?', status: 'running', at: ago(1), number: 1 }],
  },
  {
    ...base, id: 'chat-3', workflow_run_id: 'wr-working.T1', node: 'plan', number: 1, created_at: ago(25), updated_at: ago(15), turns: 3,
    title: 'Is T2 blocked by T1?',
    items: [
      turn(4, 'Is T2 blocked by T1?', 'Yes, T2 needs the list component from T1.', 1, 25),
      turn(5, 'Could they go in parallel?', 'Only if T2 mocks the list. I would not.', 1, 20),
      { ...turn(6, 'And the tests?', '', 1, 15), status: 'failed', reply: undefined, error: 'agent exited: context deadline exceeded' },
    ],
  },
]

export const chatViews = (): ChatView[] =>
  chats.map((c) => ({
    id: c.id, workflow_run_id: c.workflow_run_id, node: c.node, number: c.number, edge: c.edge, created_by: c.created_by,
    created_at: c.created_at, updated_at: c.updated_at, turns: c.turns, status: c.status, title: c.title,
  }))

// the newest node run per agent node, that a message goes to; plan of the
// workflow run has no chat yet
export const chatTargets: ChatTarget[] = [
  { workflow_run_id: 'wr-working', node: 'plan', number: 1, subject: 'glothriel/orc#101' },
  { workflow_run_id: 'wr-working', node: 'develop', number: 2, subject: 'glothriel/orc#101' },
  { workflow_run_id: 'wr-working.T1.a', node: 'develop', number: 1, subject: 'T1.a: the table' },
  { workflow_run_id: 'wr-working.T1', node: 'plan', number: 1, subject: 'T1: the list' },
]

export const edgeInfos: EdgeInfo[] = [
  { id: 'edge-1', version: 'v0.9.0', repos: ['glothriel/orc'], agents: ['claude'], connected: true, active_jobs: 2, last_seen: ago(0) },
  { id: 'edge-2', version: 'v0.9.0', repos: ['glothriel/other'], agents: ['claude'], connected: false, active_jobs: 0, last_seen: ago(90) },
]

// the workspace of a job; undefined for a job the control plane does not know
export function jobWorkspace(jobId: string): JobWorkspace | undefined {
  if (jobId === 'job-bare') return { repos: [] }
  if (jobId.startsWith('job-chat') || jobId === 'job-missing') return undefined
  return { repos: REPOS }
}

// the events a job stream replays when it opens
export function jobEvents(jobId: string): JobEvent[] {
  const ev = (seq: number, kind: string, data: unknown): JobEvent => ({ seq, kind, data, at: ago(10 - seq) })
  const item = chats.flatMap((c) => c.items).find((t) => t.job_id === jobId)
  if (item)
    return [
      ev(0, 'user_message', { text: item.text }),
      ...(item.reply ? [ev(1, 'agent_message', { content: { type: 'text', text: item.reply } })] : item.status === 'running' ? [ev(1, 'tool_call', { toolCallId: 't1', title: 'Read web/src/pages/WorkflowRuns.tsx', status: 'in_progress' })] : []),
    ]
  if (jobId === 'job-nogrant') return [ev(0, 'user_message', { text: 'prompt' })]
  if (jobId === 'job-bare') return [ev(0, 'grant', { egress: {}, capabilities: [] }), ev(1, 'user_message', { text: 'prompt' })]
  if (jobId === 'job-check')
    return [
      ev(0, 'grant', { egress: {}, capabilities: [] }),
      ev(1, 'shell_output', { output: 'ok  \tgithub.com/glothriel/orc/internal/cp\t1.2s\nok  \tgithub.com/glothriel/orc/internal/edge\t0.8s\n', exit_code: 0 }),
    ]
  return [
    ev(0, 'grant', {
      egress: { anthropic: {}, github: { read: ['glothriel/other'], push: [{ repo: 'glothriel/orc', branch: 'orc/issue-101' }] }, 'oci-ghcr': {} },
      capabilities: ['github.ci-logs', 'jira.comment'],
    }),
    ev(1, 'user_message', { text: `prompt of ${jobId}` }),
    ev(2, 'agent_message', { text: 'Reading the code, then ' }),
    ev(3, 'agent_message', { text: 'making the change.' }),
    ev(4, 'tool_call', { toolCallId: 't1', title: 'Read web/src/App.tsx', status: 'completed' }),
  ]
}
