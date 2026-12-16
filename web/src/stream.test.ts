import assert from 'node:assert/strict'
import { afterEach, beforeEach, test } from 'node:test'
import { type StreamMessage, subscribe } from './stream.ts'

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
  send(m: StreamMessage) {
    this.listeners.get('message')!({ data: JSON.stringify(m) })
  }
}
const open = () => FakeES.all.filter((e) => !e.closed)
const tick = () => new Promise((r) => setTimeout(r, 5))

beforeEach(() => {
  FakeES.all = []
  ;(globalThis as unknown as { EventSource: unknown }).EventSource = FakeES
})
afterEach(() => tick())

test('mounts in one tick open one connection; none is left without topics', async () => {
  const un = [subscribe('workflow_run:a/1', { onMessage() {} }), subscribe('chats', { onMessage() {} }), subscribe('chat:c', { onMessage() {} })]
  await tick()
  assert.equal(FakeES.all.length, 1)
  assert.equal(open()[0].url, '/api/stream?topic=chat%3Ac&topic=chats&topic=workflow_run%3Aa%2F1')
  un.forEach((u) => u())
  await tick()
  assert.equal(open().length, 0)
})

test('a topic is ref-counted; a topic change reconnects and every subscriber is opened', async () => {
  let opened = 0
  const a = subscribe('chats', { onMessage() {}, onOpen: () => opened++ })
  const b = subscribe('chats', { onMessage() {}, onOpen: () => opened++ })
  await tick()
  open()[0].onopen!()
  assert.equal(opened, 2)
  a()
  await tick()
  assert.equal(FakeES.all.length, 1)
  const c = subscribe('chat:x', { onMessage() {} })
  await tick()
  assert.equal(FakeES.all.length, 2)
  assert.equal(open().length, 1)
  open()[0].onopen!()
  assert.equal(opened, 3)
  b()
  c()
})

test('a reconnect uses the current seq of a job', async () => {
  let seq = 0
  const got: StreamMessage[] = []
  const j = subscribe('job:demo/1/plan/1', { onMessage: (m) => got.push(m), after: () => seq })
  await tick()
  assert.equal(open()[0].url, '/api/stream?topic=job%3Ademo%2F1%2Fplan%2F1')
  open()[0].send({ topic: 'job:demo/1/plan/1', event: 'job_event', data: { seq: 7 } })
  seq = 7
  const c = subscribe('chats', { onMessage() {} })
  await tick()
  assert.equal(open()[0].url, '/api/stream?topic=chats&topic=job%3Ademo%2F1%2Fplan%2F1&after=demo%2F1%2Fplan%2F1%3A7')
  assert.equal(got.length, 1)
  j()
  c()
})

test('messages go to the subscribers of their topic; the old connection is ignored', async () => {
  const got: string[] = []
  const a = subscribe('chats', { onMessage: (m) => got.push('a' + m.event) })
  await tick()
  const old = open()[0]
  const b = subscribe('chat:x', { onMessage: (m) => got.push('b' + m.event) })
  await tick()
  old.send({ topic: 'chats', event: 'chat', data: {} })
  open()[0].send({ topic: 'chat:x', event: 'chat', data: {} })
  open()[0].send({ topic: 'chats', event: 'chat', data: {} })
  assert.deepEqual(got, ['bchat', 'achat'])
  a()
  b()
})
