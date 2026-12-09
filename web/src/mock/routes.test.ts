import assert from 'node:assert/strict'
import { test } from 'node:test'
import { parseScenarios, route } from './routes.ts'

const none = parseScenarios(null)
const get = (path: string, search = '', sc = none) => route('GET', path, search, sc)

test('the list has a workflow run of every attention state, two levels of children', () => {
  const r = get('/api/workflow-runs', '?tree=1')
  assert.notEqual(r, 'pending')
  const list = (r as { body: { attention: { state: string }; children?: unknown[] }[] }).body
  const states = new Set(list.map((x) => x.attention.state))
  for (const s of ['working', 'waiting', 'blocked', 'failed', 'done']) assert.ok(states.has(s), s)
  const root = list[0] as { children: { children: unknown[] }[] }
  assert.ok(root.children[0].children.length > 0)
})

test('scenarios of the list', () => {
  assert.equal(get('/api/workflow-runs', '?tree=1', parseScenarios('loading')), 'pending')
  assert.deepEqual(get('/api/workflow-runs', '', parseScenarios('empty')), { status: 200, body: [] })
  const e = get('/api/workflow-runs', '', parseScenarios('error'))
  assert.equal((e as { status: number }).status, 500)
  assert.equal(parseScenarios('empty, bogus,error').size, 2)
})

test('nochats empties the chats and the chat targets', () => {
  const sc = parseScenarios('nochats')
  assert.deepEqual(get('/api/chats', '', sc), { status: 200, body: [] })
  assert.deepEqual(get('/api/workflow-runs/wr-working/chats', '?tree=1', sc), { status: 200, body: [] })
  assert.deepEqual(get('/api/workflow-runs/wr-working/chat-targets', '', sc), { status: 200, body: [] })
  const t = get('/api/workflow-runs/wr-working/chat-targets') as { body: unknown[] }
  assert.ok(t.body.length > 1)
})

test('an unmocked path answers 501', () => {
  assert.deepEqual(route('GET', '/api/nothing', '', none), { status: 501, body: { error: 'not mocked: GET /api/nothing' } })
  assert.equal((route('DELETE', '/api/chats/chat-1', '', none) as { status: number }).status, 501)
})

test('starting a chat: existing, new and the start error', () => {
  const start = (id: string, node: string, number: number) => route('POST', `/api/workflow-runs/${id}/chats`, '', none, { node, number }) as { status: number; body: { id?: string; error?: string } }
  assert.equal(start('wr-working', 'develop', 1).body.id, 'chat-1')
  assert.equal(start('wr-working.T1.a', 'develop', 2).body.id, 'chat-new')
  const bad = start('wr-working.T1', 'plan', 1)
  assert.equal(bad.status, 409)
  assert.ok(bad.body.error)
})

test('a chat, a message and a missing chat', () => {
  assert.equal((get('/api/chats/chat-1') as { status: number }).status, 200)
  assert.equal((route('POST', '/api/chats/chat-1/messages', '', none, { text: 'hi' }) as { status: number }).status, 200)
  assert.equal((get('/api/chats/nope') as { status: number }).status, 404)
})

test('subject links: github, jira, slack, none, extra output links and a child with its own icon', () => {
  type R = { id: string; subject_link?: { system: string }; links?: unknown[]; children?: R[] }
  const list = (get('/api/workflow-runs', '?tree=1') as { body: R[] }).body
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
