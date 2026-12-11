import assert from 'node:assert/strict'
import { test } from 'node:test'
import { jobEvents } from './data.ts'
import { parseScenarios, route } from './routes.ts'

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

test('nochats empties the chats and the chat targets', () => {
  const sc = parseScenarios('nochats')
  assert.deepEqual(get('/api/workflow-runs/wr-working/chats', '?tree=1', sc), { status: 200, body: [] })
  assert.deepEqual(get('/api/workflow-runs/wr-working/chat-targets', '', sc), { status: 200, body: [] })
  const t = get('/api/workflow-runs/wr-working/chat-targets') as { body: unknown[] }
  assert.ok(t.body.length > 1)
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
})

test('a chat: moves_to, the scenarios offline, ended and chaterror, and a missing chat', () => {
  const chat = (sc = none) => get('/api/chats/chat-1', '', sc) as { status: number; body: { moves_to?: number; edge_connected?: boolean; workflow_run_running?: boolean } }
  assert.equal(chat().status, 200)
  assert.equal(chat().body.moves_to, 2)
  assert.equal(chat(parseScenarios('offline')).body.edge_connected, false)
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
  assert.equal(get('/api/workflow-runs/wr-working/chat-targets', '', parseScenarios('loading')), 'pending')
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
  assert.deepEqual(new Set(links().map((l) => l.system)), new Set(['github', 'jira', 'slack']))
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
