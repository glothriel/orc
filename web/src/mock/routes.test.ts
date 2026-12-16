import assert from 'node:assert/strict'
import { test } from 'node:test'
import { jobEvents } from './data.ts'
import { parseScenarios, route, streamReplay } from './routes.ts'

const none = parseScenarios(null)
const get = (path: string, search = '', sc = none) => route('GET', path, search, sc)

test('the list has a workflow run of every attention state, two levels of children', () => {
  const r = get('/api/workflow-runs', '?tree=1')
  assert.notEqual(r, 'pending')
  const list = (r as { body: { items: { attention: { state: string }; children?: unknown[] }[] } }).body.items
  const states = new Set(list.map((x) => x.attention.state))
  for (const s of ['working', 'waiting', 'blocked', 'failed', 'done']) assert.ok(states.has(s), s)
  const root = list[0] as { children: { children: unknown[] }[] }
  assert.ok(root.children[0].children.length > 0)
})

test('scenarios of the list', () => {
  assert.equal(get('/api/workflow-runs', '?tree=1', parseScenarios('loading')), 'pending')
  assert.deepEqual(get('/api/workflow-runs', '', parseScenarios('empty')), { status: 200, body: { items: [], total: 0 } })
  const e = get('/api/workflow-runs', '', parseScenarios('error'))
  assert.equal((e as { status: number }).status, 500)
  assert.equal(parseScenarios('empty, bogus,error').size, 2)
})

test('the list is paged: more than one page of roots, size and page, bad values, shrink', () => {
  type Page = { items: { id: string }[]; total: number }
  const page = (search: string, sc = none) => (get('/api/workflow-runs', search, sc) as { body: Page }).body
  const first = page('?tree=1')
  assert.equal(first.items.length, 15)
  assert.ok(first.total > 30)
  assert.equal(page('?tree=1&page=2').items.length, 15)
  assert.equal(page('?tree=1&size=100').items.length, first.total)
  assert.deepEqual(page(`?tree=1&page=${first.total}`).items, [])
  for (const bad of ['page=0', 'page=x', 'size=0', 'size=101']) {
    assert.equal((get('/api/workflow-runs', `?${bad}`) as { status: number }).status, 400, bad)
  }
  const shrink = parseScenarios('shrink')
  assert.equal(page('?page=2', shrink).total, first.total)
  assert.deepEqual(page('?page=3', shrink), { items: [], total: 20 })
})

test('nochats empties the chats', () => {
  const sc = parseScenarios('nochats')
  assert.deepEqual(get('/api/workflow-runs/wr-working/chats', '?tree=1', sc), { status: 200, body: [] })
})

test('an ended workflow run serves its chat', () => {
  const r = get('/api/workflow-runs/wr-done/chats') as { body: { id: string; node: string }[] }
  assert.deepEqual(r.body.map((c) => [c.id, c.node]), [['chat-4', 'develop']])
  const d = get('/api/chats/chat-4') as { status: number; body: { workflow_run_running: boolean } }
  assert.equal(d.status, 200)
  assert.equal(d.body.workflow_run_running, false)
})

test('an unmocked path answers 501', () => {
  assert.deepEqual(route('GET', '/api/nothing', '', none), { status: 501, body: { error: 'not mocked: GET /api/nothing' } })
  assert.equal((route('DELETE', '/api/chats/chat-1', '', none) as { status: number }).status, 501)
})

test('sending a message answers the chat of the node, 400 for empty text', () => {
  const send = (id: string, node: string, text: string) =>
    route('POST', `/api/workflow-runs/${id}/chats`, '', none, { node, text }) as { status: number; body: { chat_id?: string; job_id?: string; error?: string } }
  const first = send('wr-working', 'develop', 'hi')
  assert.equal(first.status, 202)
  assert.equal(first.body.chat_id, 'chat-1')
  assert.ok(first.body.job_id)
  assert.equal(send('wr-working.T1.a', 'develop', 'hi').body.chat_id, 'chat-2')
  assert.equal(send('wr-working', 'develop', ' ').status, 400)
  assert.equal(send('wr-working', 'develop', 'please FAIL').status, 502)
})

test('a chat: moves_to, the scenarios offline, ended and chaterror, and a missing chat', () => {
  const chat = (sc = none) => get('/api/chats/chat-1', '', sc) as { status: number; body: { moves_to?: number; worker_connected?: boolean; workflow_run_running?: boolean } }
  assert.equal(chat().status, 200)
  assert.equal(chat().body.moves_to, 2)
  assert.equal(chat(parseScenarios('offline')).body.worker_connected, false)
  const ended = chat(parseScenarios('ended')).body
  assert.equal(ended.workflow_run_running, false)
  assert.equal(ended.moves_to, undefined)
  assert.equal(chat(parseScenarios('chaterror')).status, 500)
  assert.equal((get('/api/chats/nope') as { status: number }).status, 404)
  assert.equal((route('POST', '/api/chats/chat-1/messages', '', none, { text: 'hi' }) as { status: number }).status, 501)
  assert.equal((get('/api/chats') as { status: number }).status, 501)
})

test('the chat list and targets answer loading and error', () => {
  assert.equal(get('/api/workflow-runs/wr-working/chats', '?tree=1', parseScenarios('loading')), 'pending')
  assert.equal((get('/api/workflow-runs/wr-working/chats', '?tree=1', parseScenarios('error')) as { status: number }).status, 500)
})

test('subject links: github, jira, slack, none, extra output links and a child with its own icon', () => {
  type R = { id: string; subject_link?: { system: string }; links?: unknown[]; children?: R[] }
  const list = (get('/api/workflow-runs', '?tree=1') as { body: { items: R[] } }).body.items
  const systems = new Set(list.map((x) => x.subject_link?.system))
  for (const s of ['github', 'jira', 'slack', undefined]) assert.ok(systems.has(s), String(s))
  const done = list.find((x) => x.id === 'wr-done')!
  assert.equal(done.subject_link?.system, 'github')
  assert.ok((done.links?.length ?? 0) > 1)
  assert.equal(list.find((x) => x.id === 'wr-working')!.children![0].subject_link?.system, 'jira')
})

test('plugin UI: entries by default, none with nometa', () => {
  const links = (sc = none) => ((get('/api/plugins/ui', '', sc) as { body: { links: { system: string }[] } }).body.links)
  assert.deepEqual(new Set(links().map((l) => l.system)), new Set(['github', 'jira', 'slack', 'discord']))
  assert.deepEqual(links(parseScenarios('nometa')), [])
})

test('every job stream starts with a grant event; a shell job has no egress', () => {
  const first = (id: string) => jobEvents(id)[0] as { kind: string; data: { egress: Record<string, unknown>; capabilities: string[] } }
  assert.equal(first('job-develop').kind, 'grant')
  assert.ok(Object.keys(first('job-develop').data.egress).length > 0)
  assert.ok(first('job-develop').data.capabilities.length > 0)
  assert.equal(first('job-check').kind, 'grant')
  assert.deepEqual(first('job-check').data.egress, {})
  assert.equal(jobEvents('job-check')[1].kind, 'shell_output')
})

test('a job workspace: repos, none and an unknown job', () => {
  type W = { body: { repos: { repo: string; read_only: boolean }[] } }
  const w = get('/api/jobs/job-develop/workspace') as W
  assert.deepEqual(w.body.repos.map((r) => r.read_only), [false, true])
  assert.deepEqual((get('/api/jobs/job-bare/workspace') as W).body.repos, [])
  assert.equal((get('/api/jobs/job-missing/workspace') as { status: number }).status, 404)
  assert.equal(jobEvents('job-nogrant').some((e) => e.kind === 'grant'), false)
})

test('GET /api/ui per scenario', () => {
  const ui = (s: string | null) => (get('/api/ui', '', parseScenarios(s)) as { status: number; body: { title: string; icon: string } })
  assert.deepEqual(ui(null), { status: 200, body: { title: 'orc', icon: '' } })
  assert.deepEqual(ui('title').body, { title: 'Acme Automation', icon: '' })
  assert.ok(ui('branded').body.icon.startsWith('data:image/svg+xml,'))
  assert.deepEqual(ui('badicon').body, { title: 'Acme Automation', icon: '/api/ui/icon' })
  assert.deepEqual(get('/api/ui/icon'), { status: 501, body: { error: 'not mocked: GET /api/ui/icon' } })
})

test('wr-large has a workflow of 60 nodes', () => {
  const d = (get('/api/workflow-runs/wr-large') as { body: { workflow: { nodes: unknown[]; edges: unknown[] } } }).body
  assert.equal(d.workflow.nodes.length, 60)
  assert.ok(d.workflow.edges.length > 60)
})

test('the map fixtures have 30, 60 and no items', () => {
  const items = (id: string) => (get(`/api/workflow-runs/${id}`) as { body: { maps: { run: string; items: { child_id?: string }[] }[] } }).body.maps[0]
  assert.equal(items('wr-cellmap').items.length, 30)
  assert.equal(items('wr-bigmap').items.length, 60)
  assert.equal(items('wr-emptymap').items.length, 0)
  assert.equal(items('wr-emptymap').run, 'task')
  assert.ok(items('wr-cellmap').items.some((i) => i.child_id))
  assert.ok(items('wr-cellmap').items.some((i) => !i.child_id))
})

test('wr-fan has a sender with several ports to one node, a wait node and a wide hub', () => {
  const w = (get('/api/workflow-runs/wr-fan') as { body: { workflow: { nodes: { id: string; ports: string[] }[]; edges: { from: string; to: string }[] } } }).body.workflow
  assert.ok(w.edges.filter((e) => e.from === 'triage' && e.to === 'route').length > 1)
  assert.ok(w.nodes.find((n) => n.id === 'wait_review')!.ports.includes('timeout'))
  assert.ok(w.nodes.find((n) => n.id === 'route')!.ports.length >= 8)
})

test('wr-defaults has defaults.on, a fan-in of 6 and explicit routes to the same target', () => {
  const w = (get('/api/workflow-runs/wr-defaults') as { body: { workflow: { defaults?: { on?: Record<string, string> }; edges: { from: string; port: string; to: string }[] } } }).body.workflow
  assert.deepEqual(w.defaults, { on: { fail: 'escalate' } })
  const fanIn = new Set(w.edges.filter((e) => e.port === 'fail' && e.to === 'escalate').map((e) => e.from))
  assert.ok(fanIn.size >= 5)
  assert.ok(w.edges.some((e) => e.port === 'fail' && e.to !== 'escalate'))
  assert.ok(w.edges.some((e) => e.port !== 'fail' && e.to === 'escalate'))
  assert.equal((get('/api/workflow-runs/wr-fan') as { body: { workflow: { defaults?: unknown } } }).body.workflow.defaults, undefined)
})

test('GET /api/workers lists the workers', () => {
  const r = get('/api/workers') as { status: number; body: { id: string; connected: boolean }[] }
  assert.equal(r.status, 200)
  assert.ok(r.body.length >= 2)
  assert.ok(r.body.some((w) => w.connected) && r.body.some((w) => !w.connected))
})

test('/api/stream replays the events of job: topics after their seq', () => {
  const all = streamReplay('?topic=chats&topic=job%3Ajob-check&topic=job%3Ajob-develop')
  assert.deepEqual(new Set(all.map((m) => m.topic)), new Set(['job:job-check', 'job:job-develop']))
  assert.ok(all.every((m) => m.event === 'job_event'))
  const rest = streamReplay('?topic=job%3Ajob-check&after=job-check%3A0')
  assert.equal(rest.length, 1)
  assert.deepEqual(streamReplay('?topic=job%3Ajob-check&after=job-check%3A1'), [])
})

test('GET /api/jobs/{id}/events gives the events after a seq', () => {
  const all = get('/api/jobs/job-check/events') as { status: number; body: unknown[] }
  assert.equal(all.status, 200)
  assert.equal(all.body.length, 1)
  assert.deepEqual((get('/api/jobs/job-check/events', '?after=1') as { body: unknown[] }).body, [])
})

test('the async fixtures serve asyncs: running inline, failed run: child, loop, never run, 10 children', () => {
  type A = { node: string; node_run: number; status: string; inline: boolean; job_id?: string; error?: string }
  const asyncs = (id: string) => (get(`/api/workflow-runs/${id}`) as { body: { asyncs: A[] } }).body.asyncs
  assert.deepEqual(asyncs('wr-async-none'), [])
  const running = asyncs('wr-async-running')
  assert.ok(running[0].inline && running[0].status === 'running' && running[0].job_id)
  assert.ok(asyncs('wr-async-failed')[0].error)
  const runChild = asyncs('wr-async-run')[0]
  assert.ok(!runChild.inline && !runChild.job_id)
  assert.equal(asyncs('wr-async-loop').length, 6)
  assert.equal(asyncs('wr-asyncs-b').filter((c) => c.node === 'child_many').length, 10)
  assert.deepEqual(asyncs('wr-cellmap'), [])
  const events = (get(`/api/jobs/${running[0].job_id}/events`) as { body: unknown[] }).body
  assert.ok(events.length > 0)
})
