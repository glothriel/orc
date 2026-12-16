import assert from 'node:assert/strict'
import { afterEach, beforeEach, test } from 'node:test'
import type { JobEvent } from './api.ts'
import { subscribe } from './stream.ts'
import { JobHold } from './useJobEvents.ts'

class FakeES {
  static all: FakeES[] = []
  onopen: (() => void) | null = null
  onerror: (() => void) | null = null
  closed = false
  listeners = new Map<string, (ev: unknown) => void>()
  url: string
  constructor(url: string) {
    this.url = url
    FakeES.all.push(this)
  }
  addEventListener(name: string, f: (ev: unknown) => void) {
    this.listeners.set(name, f)
  }
  close() {
    this.closed = true
  }
  send(topic: string, e: JobEvent) {
    this.listeners.get('message')!({ data: JSON.stringify({ topic, event: 'job_event', data: e }) })
  }
}
const open = () => FakeES.all.filter((e) => !e.closed)
const tick = () => new Promise((r) => setTimeout(r, 5))
const ev = (seq: number): JobEvent => ({ seq, kind: 'message', data: {} }) as unknown as JobEvent

let fetched: string[] = []
let reply: JobEvent[] = []

beforeEach(() => {
  FakeES.all = []
  fetched = []
  reply = []
  const g = globalThis as unknown as Record<string, unknown>
  g.EventSource = FakeES
  g.fetch = async (url: string) => {
    fetched.push(url)
    return { ok: true, json: async () => reply }
  }
})
afterEach(() => tick())

test('a running job subscribes to job:<id>, dedups, and a reconnect by another topic resumes at the current seq', async () => {
  const hold = new JobHold('j1', () => {})
  const stop = hold.follow(true)
  await tick()
  assert.equal(open().length, 1)
  assert.equal(open()[0].url, '/api/stream?topic=job%3Aj1')
  open()[0].send('job:j1', ev(1))
  open()[0].send('job:j1', ev(2))
  open()[0].send('job:j1', ev(2))
  assert.deepEqual(hold.events.map((e) => e.seq), [1, 2])
  const other = subscribe('chats', { onMessage() {} })
  await tick()
  assert.equal(open().length, 1)
  assert.equal(open()[0].url, '/api/stream?topic=chats&topic=job%3Aj1&after=j1%3A2')
  assert.equal(fetched.length, 0)
  other()
  stop()
  await tick()
  assert.equal(open().length, 0)
})

test('an ended job is fetched once and holds no topic', async () => {
  reply = [ev(1), ev(2)]
  const hold = new JobHold('j2', () => {})
  const stop = hold.follow(false)
  await tick()
  assert.deepEqual(fetched, ['/api/jobs/j2/events?after=0'])
  assert.equal(FakeES.all.length, 0)
  assert.deepEqual(hold.events.map((e) => e.seq), [1, 2])
  assert.equal(hold.live, false)
  stop()
})

test('running to ended fetches only after the last seq held and appends', async () => {
  const hold = new JobHold('j3', () => {})
  const stop = hold.follow(true)
  await tick()
  open()[0].send('job:j3', ev(1))
  open()[0].send('job:j3', ev(2))
  stop()
  reply = [ev(3), ev(4)]
  const stop2 = hold.follow(false)
  await tick()
  assert.deepEqual(fetched, ['/api/jobs/j3/events?after=2'])
  assert.deepEqual(hold.events.map((e) => e.seq), [1, 2, 3, 4])
  stop2()
})

test('a chat of two turns and a side panel hold one connection', async () => {
  const holds = ['a', 'b', 'c'].map((id) => new JobHold(id, () => {}))
  const stops = holds.map((h) => h.follow(true))
  await tick()
  assert.equal(open().length, 1)
  stops.forEach((s) => s())
})

test('running with the connection open to ended: live turns false and the holder is told', async () => {
  let changes = 0
  const hold = new JobHold('j5', () => changes++)
  const stop = hold.follow(true)
  await tick()
  open()[0].onopen!()
  assert.equal(hold.live, true)
  stop()
  const before = changes
  const stop2 = hold.follow(false)
  assert.equal(hold.live, false)
  assert.equal(changes, before + 1)
  await tick()
  stop2()
})
