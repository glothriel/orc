// Typed fixtures of the mock backend. A change of ../api types that makes one
// stale fails `npx tsc -b`.
import type {
  Attention,
  ChatDetail,
  ChatView,
  DefEdge,
  DefNode,
  WorkerInfo,
  JobEvent,
  JobWorkspace,
  MapExpansion,
  AsyncChild,
  NodeRun,
  State,
  Workflow,
  WorkflowRun,
  WorkflowRunDetail,
} from '../api.ts'

const ago = (min: number) => new Date(Date.now() - min * 60_000).toISOString()

const nodes: DefNode[] = [
  { id: 'plan', type: 'agent', ports: ['next', 'failed'], attrs: { capabilities: { 'github.workflow-run-logs': {} } }, sandbox: { egress: { anthropic: {}, github: { read: ['glothriel/orc'] } } } },
  { id: 'tasks', type: 'map', ports: ['next', 'failed'] },
  { id: 'develop', type: 'agent', ports: ['next', 'failed'], attrs: { capabilities: { 'github.workflow-run-logs': {}, 'jira.comment': {} } }, sandbox: { egress: { anthropic: {}, github: { read: ['glothriel/other'], push: [{ repo: 'glothriel/orc', branch: 'orc/issue-{{ .number }}' }] }, 'oci-ghcr': {} } } },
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
  asyncs?: AsyncChild[]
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
      nr('plan', 1, 'done', 60, { port: 'next', job_id: 'job-plan', worker: 'worker-1' }),
      nr('tasks', 1, 'done', 50, { port: 'next' }),
      nr('develop', 1, 'done', 30, { port: 'next', job_id: 'job-develop-1', worker: 'worker-1', output: { chat_session_id: 'sess-d1' } }),
      nr('check', 1, 'done', 20, { port: 'fail', job_id: 'job-check' }),
      nr('develop', 2, 'running', 6, { job_id: 'job-develop', worker: 'worker-1', output: { chat_session_id: 'sess-d2' }, effects: [{ kind: 'commit', label: 'T1: add the list' }, { kind: 'issue', label: 'Comment added to jira:ORC-12' }] }),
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
    node_runs: [nr('develop', 1, 'running', 4, { job_id: 'job-child', worker: 'worker-1' })],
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
    node_runs: [nr('develop', 1, 'done', 90, { port: 'next', job_id: 'job-develop', worker: 'worker-1' }), nr('check', 1, 'done', 70, { port: 'pass' }), nr('wait_review', 1, 'running', 30)],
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
    node_runs: [nr('develop', 1, 'failed', 60, { port: 'failed', error: 'the agent needs a decision', job_id: 'job-bare', worker: 'worker-1' })],
    maps: [],
  },
  {
    run: run('wr-failed', 'glothriel/orc#104', 'failed', { state: 'failed', reason: 'worker lost', node: 'develop', number: 1, since: ago(200) }, {
      error: 'worker lost',
    }),
    state: st('develop', { failure: { node: 'develop', number: 1, port: 'failed', error: 'worker lost' } }),
    node_runs: [nr('develop', 1, 'failed', 210, { port: 'failed', error: 'worker lost', job_id: 'job-nogrant' })],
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
      nr('develop', 1, 'done', 360, { port: 'next', job_id: 'job-develop', worker: 'worker-1' }),
      nr('check', 1, 'done', 340, { port: 'pass', job_id: 'job-check', worker: 'worker-1' }),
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
      nr('develop', 1, 'done', 200, { port: 'next', job_id: 'job-develop', worker: 'worker-1' }),
      nr('check', 1, 'failed', 190, { port: 'fail', error: 'go test failed' }),
      nr('develop', 2, 'done', 180, { port: 'next', job_id: 'job-develop', worker: 'worker-1' }),
      nr('check', 2, 'failed', 170, { port: 'fail', error: 'go test failed' }),
      nr('develop', 3, 'done', 160, { port: 'next', job_id: 'job-develop', worker: 'worker-1' }),
      nr('check', 3, 'failed', 150, { port: 'exhausted', error: 'go test failed' }),
      nr('finish', 1, 'done', 81),
    ],
    maps: [],
  },
]

// a map with 30 and one with 60 items, and one without items
const bigStates = ['done', 'done', 'done', 'failed', 'running', 'pending', 'pending', 'done']
const bigMap = (n: number): MapExpansion => ({
  node: 'tasks',
  run: 'task',
  items: Array.from({ length: n }, (_, i) => {
    const status = bigStates[i % bigStates.length]
    return { key: `T${i + 1}`, needs: [], status, ...(status === 'pending' && i % 16 === 5 ? {} : { child_id: 'wr-working.T1' }) }
  }),
})
const mapFixture = (id: string, subject: string, items: MapExpansion): Fixture => ({
  run: run(id, subject, 'running', { state: 'working', node: 'tasks', since: ago(5) }),
  state: st('tasks'),
  node_runs: [nr('plan', 1, 'done', 60, { port: 'next' }), nr('tasks', 1, 'running', 50)],
  maps: [items],
})
fixtures.push(
  mapFixture('wr-cellmap', 'glothriel/orc#201', bigMap(30)),
  mapFixture('wr-bigmap', 'glothriel/orc#202', bigMap(60)),
  mapFixture('wr-emptymap', 'glothriel/orc#203', { node: 'tasks', run: 'task', items: [] }),
)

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

// a workflow of 60 nodes in 12 layers of 5, for measuring the graph layout
const largeWorkflow: Workflow = (() => {
  const ns: DefNode[] = []
  const es: DefEdge[] = []
  for (let i = 0; i < 60; i++) {
    ns.push({ id: `step-${i + 1}`, type: i === 59 ? 'end' : 'shell', ports: i === 59 ? [] : ['next', 'fail'] })
    if (i >= 5) es.push({ from: `step-${i - 4}`, port: 'next', to: `step-${i + 1}` })
    if (i >= 6) es.push({ from: `step-${i - 5}`, port: 'fail', to: `step-${i + 1}` })
  }
  return { name: 'large', hash: 'h-large-1', nodes: ns, edges: es }
})()
fixtures.push({
  run: run('wr-large', 'glothriel/orc#107', 'running', { state: 'working', node: 'step-20', number: 1, since: ago(3) }, { workflow: 'large', workflow_hash: largeWorkflow.hash }),
  state: st('step-20'),
  node_runs: Array.from({ length: 19 }, (_, i) => nr(`step-${i + 1}`, 1, 'done', 60 - i, { port: 'next' })).concat([nr('step-20', 1, 'running', 3)]),
  maps: [],
})

// a hub with many ports, a sender with several ports to one node and a wait
// node with several event types, for the pills of the selected node
const fanWorkflow: Workflow = {
  name: 'fan',
  hash: 'h-fan-1',
  nodes: [
    { id: 'triage', type: 'shell', ports: ['pass', 'warn', 'fail'] },
    { id: 'route', type: 'shell', ports: ['bug', 'feature', 'docs', 'chore', 'security', 'question', 'duplicate', 'invalid'] },
    { id: 'wait_review', type: 'wait', ports: ['github:pull_request_review', 'github:issue_comment', 'timeout'] },
    { id: 'merge', type: 'shell', ports: ['next', 'fail'] },
    { id: 'finish', type: 'end', ports: [] },
  ],
  edges: [
    { from: 'triage', port: 'pass', to: 'route' },
    { from: 'triage', port: 'warn', to: 'route' },
    { from: 'triage', port: 'fail', to: 'finish' },
    ...['bug', 'feature', 'docs', 'chore', 'security', 'question', 'duplicate', 'invalid'].map((port): DefEdge => ({ from: 'route', port, to: port === 'bug' ? 'wait_review' : port === 'feature' ? 'merge' : 'finish' })),
    { from: 'wait_review', port: 'github:pull_request_review', to: 'merge' },
    { from: 'wait_review', port: 'github:issue_comment', to: 'merge' },
    { from: 'wait_review', port: 'timeout', to: 'finish' },
    { from: 'merge', port: 'next', to: 'finish' },
    { from: 'merge', port: 'fail', to: 'route' },
  ],
}
fixtures.push({
  run: run('wr-fan', 'glothriel/orc#108', 'running', { state: 'waiting', node: 'wait_review', number: 1, since: ago(9) }, { workflow: 'fan', workflow_hash: fanWorkflow.hash }),
  state: st('wait_review'),
  node_runs: [nr('triage', 1, 'done', 30, { port: 'pass' }), nr('route', 1, 'done', 20, { port: 'bug' }), nr('wait_review', 1, 'running', 9)],
  maps: [],
})

// a workflow with defaults.on: 6 steps with the default `fail` edge to `escalate`
// (a fan-in of 6), one step with an explicit `fail` route to another node and
// one with an explicit other port (`warn`) to the same target
const defaultsWorkflow: Workflow = (() => {
  const steps = Array.from({ length: 6 }, (_, i) => `step-${i + 1}`)
  const nodes: DefNode[] = [
    ...steps.map((id): DefNode => ({ id, type: 'shell', ports: id === 'step-6' ? ['next', 'fail', 'warn'] : ['next', 'fail'] })),
    { id: 'cleanup', type: 'shell', ports: ['next'] },
    { id: 'escalate', type: 'end', ports: [] },
    { id: 'done', type: 'end', ports: [] },
  ]
  const edges: DefEdge[] = [
    ...steps.slice(0, -1).map((id, i): DefEdge => ({ from: id, port: 'next', to: steps[i + 1] })),
    { from: 'step-6', port: 'next', to: 'cleanup' },
    ...steps.map((id): DefEdge => ({ from: id, port: 'fail', to: id === 'step-5' ? 'cleanup' : 'escalate' })),
    { from: 'step-6', port: 'warn', to: 'escalate' },
    { from: 'cleanup', port: 'next', to: 'done' },
  ]
  return { name: 'defaults', hash: 'h-defaults-1', nodes, edges, defaults: { on: { fail: 'escalate' } } }
})()
fixtures.push({
  run: run('wr-defaults', 'glothriel/orc#109', 'running', { state: 'working', node: 'step-3', number: 1, since: ago(4) }, { workflow: 'defaults', workflow_hash: defaultsWorkflow.hash }),
  state: st('step-3'),
  node_runs: [nr('step-1', 1, 'done', 30, { port: 'next' }), nr('step-2', 1, 'done', 20, { port: 'next' }), nr('step-3', 1, 'running', 4)],
  maps: [],
})

// async nodes: one per child state, for the badges of the graph and the steps;
// defaults.on sends `failed` of six nodes to `escalate`, so they have a left-out badge
type ChildState = 'none' | 'working' | 'waiting' | 'blocked' | 'done' | 'failed' | 'terminated' | 'interrupted' | 'mixed' | 'many'
const asyncGraphWorkflow = (name: string, childStates: ChildState[]): Workflow => ({
  name,
  hash: `h-${name}-1`,
  nodes: [
    { id: 'start', type: 'shell', ports: childStates.map((s) => 'to_' + s) },
    ...childStates.map((s): DefNode => ({ id: 'child_' + s, type: 'async', ports: ['started', 'failed'] })),
    { id: 'finish', type: 'end', ports: [] },
    { id: 'escalate', type: 'end', ports: [] },
  ],
  edges: [
    ...childStates.map((s): DefEdge => ({ from: 'start', port: 'to_' + s, to: 'child_' + s })),
    ...childStates.map((s): DefEdge => ({ from: 'child_' + s, port: 'started', to: 'finish' })),
    ...childStates.map((s): DefEdge => ({ from: 'child_' + s, port: 'failed', to: 'escalate' })),
  ],
  defaults: { on: { failed: 'escalate' } },
})
const asyncsA = asyncGraphWorkflow('asyncs-a', ['none', 'working', 'waiting', 'blocked', 'mixed', 'done'])
const asyncsB = asyncGraphWorkflow('asyncs-b', ['failed', 'terminated', 'interrupted', 'many'])
const ach = (id: string, node: string, n: number, status: string, extra: Partial<AsyncChild> = {}): AsyncChild => ({
  node, node_run: n, child_id: `${id}.${node}.${n}`, status, created_at: ago(14 - n), updated_at: status === 'running' ? ago(0) : ago(9), inline: true, job_id: `job-child-${node}-${n}`, ...extra,
})
const att = (state: Attention['state'], reason?: string): Attention => ({ state, reason, node: 'develop', since: ago(3) })
const asyncGraphRun = (id: string, wf: Workflow, asyncs: AsyncChild[]): Fixture => ({
  run: run(id, 'glothriel/orc#59', 'running', { state: 'working', node: 'start', since: ago(14) }, { workflow: wf.name, workflow_hash: wf.hash }),
  state: st('start'),
  node_runs: [
    nr('start', 1, 'done', 15, { port: 'to_none' }),
    ...wf.nodes.filter((n) => n.type === 'async').flatMap((n) => Array.from({ length: n.id === 'child_none' ? 0 : n.id === 'child_many' ? 10 : n.id === 'child_mixed' ? 4 : 1 }, (_, i) => i + 1).map((k) => nr(n.id, k, 'done', 14 - k, { port: 'started' }))),
  ],
  maps: [],
  asyncs,
})
fixtures.push(
  asyncGraphRun('wr-asyncs-a', asyncsA, [
    ach('wr-asyncs-a', 'child_working', 1, 'running', { attention: att('working') }),
    ach('wr-asyncs-a', 'child_waiting', 1, 'running', { attention: att('waiting', 'waiting for a review') }),
    ach('wr-asyncs-a', 'child_blocked', 1, 'running', { attention: att('blocked', 'the agent asked a question') }),
    ach('wr-asyncs-a', 'child_mixed', 1, 'done'),
    ach('wr-asyncs-a', 'child_mixed', 2, 'done'),
    ach('wr-asyncs-a', 'child_mixed', 3, 'done'),
    ach('wr-asyncs-a', 'child_mixed', 4, 'running', { attention: att('working') }),
    ach('wr-asyncs-a', 'child_done', 1, 'done', { output: { verdict: 'approved' } }),
  ]),
  asyncGraphRun('wr-asyncs-b', asyncsB, [
    ach('wr-asyncs-b', 'child_failed', 1, 'failed', { error: 'worker lost' }),
    ach('wr-asyncs-b', 'child_terminated', 1, 'terminated'),
    ach('wr-asyncs-b', 'child_interrupted', 1, 'interrupted'),
    ...[1, 2, 3, 4, 5, 6, 7, 8, 9, 10].map((n) => ach('wr-asyncs-b', 'child_many', n, n === 10 ? 'running' : n === 4 ? 'failed' : n === 7 ? 'terminated' : 'done', n === 10 ? { attention: att('working') } : {})),
  ]),
)

// an async node with concurrency: two children began, two wait for a slot
const queuedWorkflow: Workflow = {
  name: 'asyncs-queued',
  hash: 'h-asyncs-queued-1',
  nodes: [
    { id: 'start', type: 'shell', ports: ['next'] },
    { id: 'child_limited', type: 'async', ports: ['started', 'failed'], attrs: { concurrency: 2 } },
    { id: 'finish', type: 'end', ports: [] },
  ],
  edges: [
    { from: 'start', port: 'next', to: 'child_limited' },
    { from: 'child_limited', port: 'started', to: 'finish' },
  ],
}
fixtures.push({
  run: run('wr-asyncs-queued', 'glothriel/orc#66', 'running', { state: 'working', node: 'start', since: ago(14) }, { workflow: queuedWorkflow.name, workflow_hash: queuedWorkflow.hash }),
  state: st('start'),
  node_runs: [
    nr('start', 1, 'done', 15, { port: 'next' }),
    ...[1, 2, 3, 4].map((k) => nr('child_limited', k, 'done', 14 - k, { port: 'started' })),
  ],
  maps: [],
  asyncs: [
    ach('wr-asyncs-queued', 'child_limited', 1, 'done'),
    ach('wr-asyncs-queued', 'child_limited', 2, 'running', { attention: att('working') }),
  ],
})

// the node panel of an async node: one workflow per case, a `start` and a `review` node
const panelWorkflow: Workflow = {
  name: 'review-async',
  hash: 'h-review-async-1',
  nodes: [
    { id: 'start', type: 'shell', ports: ['next'] },
    { id: 'review', type: 'async', ports: ['started', 'failed'] },
    { id: 'wait_review', type: 'wait', ports: ['async.finished'] },
    { id: 'finish', type: 'end', ports: [] },
  ],
  edges: [
    { from: 'start', port: 'next', to: 'review' },
    { from: 'review', port: 'started', to: 'wait_review' },
    { from: 'wait_review', port: 'async.finished', to: 'finish' },
  ],
}
const panelRun = (id: string, runs: NodeRun[], asyncs: AsyncChild[]): Fixture => ({
  run: run(id, 'glothriel/orc#59', 'running', { state: 'waiting', node: 'wait_review', since: ago(8) }, { workflow: 'review-async', workflow_hash: panelWorkflow.hash }),
  state: st('wait_review'),
  node_runs: [nr('start', 1, 'done', 20, { port: 'next' }), ...runs, nr('wait_review', 1, 'running', 8)],
  maps: [],
  asyncs,
})
const rev = (n: number, min: number) => nr('review', n, 'done', min, { port: 'started' })
const pc = (id: string, n: number, status: string, extra: Partial<AsyncChild> = {}): AsyncChild => ({
  node: 'review', node_run: n, child_id: `${id}.review.${n}`, status, created_at: ago(18 - n), updated_at: status === 'running' ? ago(0) : ago(5), inline: true, job_id: `job-child-${id}-${n}`, ...extra,
})
fixtures.push(
  panelRun('wr-async-none', [rev(1, 12)], []),
  panelRun('wr-async-running', [rev(1, 12)], [pc('wr-async-running', 1, 'running', { attention: att('working') })]),
  panelRun('wr-async-failed', [rev(1, 12)], [pc('wr-async-failed', 1, 'failed', { error: 'agent exited: context deadline exceeded', output: { verdict: 'changes_requested' } })]),
  panelRun('wr-async-run', [rev(1, 12)], [pc('wr-async-run', 1, 'done', { inline: false, job_id: undefined, output: { verdict: 'approved' } })]),
  panelRun(
    'wr-async-loop',
    [1, 2, 3, 4, 5, 6].map((n) => rev(n, 18 - n * 2)),
    [
      pc('wr-async-loop', 1, 'done', { output: { verdict: 'changes_requested' } }),
      pc('wr-async-loop', 2, 'failed', { error: 'worker lost' }),
      pc('wr-async-loop', 3, 'done', { output: { verdict: 'changes_requested' } }),
      pc('wr-async-loop', 4, 'terminated'),
      pc('wr-async-loop', 5, 'done', { output: { verdict: 'approved' } }),
      pc('wr-async-loop', 6, 'running', { attention: att('working') }),
    ],
  ),
)

const workflows: Record<string, Workflow> = { feature: workflow, large: largeWorkflow, fan: fanWorkflow, defaults: defaultsWorkflow, 'asyncs-a': asyncsA, 'asyncs-b': asyncsB, 'asyncs-queued': queuedWorkflow, 'review-async': panelWorkflow }

const byId = (id: string) => fixtures.find((f) => f.run.id === id)

export function runDetail(id: string): WorkflowRunDetail | undefined {
  const f = byId(id)
  return f && { workflow_run: f.run, state: f.state, workflow: workflows[f.run.workflow] ?? workflow, node_runs: f.node_runs, maps: f.maps, asyncs: f.asyncs ?? [] }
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
const base = { worker: 'worker-1', created_by: 'alice', repos: ['glothriel/orc'], worker_connected: true, accepts_feedback: true, workflow_run_running: true, status: 'idle' }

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
  {
    ...base, id: 'chat-4', workflow_run_id: 'wr-done', node: 'develop', number: 1, created_at: ago(200), updated_at: ago(190), turns: 1,
    workflow_run_running: false, accepts_feedback: false, title: 'Why a list and not a grid?',
    items: [turn(7, 'Why a list and not a grid?', 'A list sorts and scans faster.', 1, 200)],
  },
]

export const chatViews = (): ChatView[] =>
  chats.map((c) => ({
    id: c.id, workflow_run_id: c.workflow_run_id, node: c.node, number: c.number, worker: c.worker, created_by: c.created_by,
    created_at: c.created_at, updated_at: c.updated_at, turns: c.turns, status: c.status, title: c.title,
  }))

export const workerInfos: WorkerInfo[] = [
  { id: 'worker-1', version: 'v0.9.0', repos: ['glothriel/orc'], agents: ['claude'], connected: true, active_jobs: 2, last_seen: ago(0) },
  { id: 'worker-2', version: 'v0.9.0', repos: ['glothriel/other'], agents: ['claude'], connected: false, active_jobs: 0, last_seen: ago(90) },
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
      ev(1, 'shell_output', { output: 'ok  \tgithub.com/glothriel/orc/internal/cp\t1.2s\nok  \tgithub.com/glothriel/orc/internal/worker\t0.8s\n', exit_code: 0 }),
    ]
  return [
    ev(0, 'grant', {
      egress: { anthropic: {}, github: { read: ['glothriel/other'], push: [{ repo: 'glothriel/orc', branch: 'orc/issue-101' }] }, 'oci-ghcr': {} },
      capabilities: ['github.workflow-run-logs', 'jira.comment'],
    }),
    ev(1, 'user_message', { text: `prompt of ${jobId}` }),
    ev(2, 'agent_message', { text: 'Reading the code, then ' }),
    ev(3, 'agent_message', { text: 'making the change.' }),
    ev(4, 'tool_call', { toolCallId: 't1', title: 'Read web/src/App.tsx', status: 'completed' }),
  ]
}
