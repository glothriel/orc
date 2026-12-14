import assert from 'node:assert/strict'
import { test } from 'node:test'
import type { DefNode, JobEvent } from './api.ts'
import { setupOf, summaryOf } from './setup.ts'
import { grantOf } from './useJobEvents.ts'

const ev = (seq: number, kind: string, data: unknown): JobEvent => ({ seq, kind, data, at: '' })
const node: DefNode = { id: 'develop', type: 'agent', ports: [], attrs: { capabilities: { 'x.a': {} } }, sandbox: { egress: { p: { k: 1 } } } }

test('grantOf takes the last grant event', () => {
  assert.equal(grantOf([ev(0, 'user_message', {})]), undefined)
  const g = grantOf([ev(0, 'grant', { egress: { a: {} }, capabilities: ['c'] }), ev(1, 'x', {}), ev(2, 'grant', { egress: { b: {} } })])
  assert.deepEqual(g, { egress: { b: {} }, capabilities: [] })
})

test('setupOf: declared without a grant, effective with one', () => {
  const d = setupOf(node, [], null)
  assert.deepEqual([d.declared, d.capabilities, d.proxies, d.repos], [true, ['x.a'], { p: { k: 1 } }, null])
  const e = setupOf(node, [ev(0, 'grant', { egress: {}, capabilities: [] })], [])
  assert.deepEqual([e.declared, e.capabilities, e.proxies, e.repos], [false, [], {}, []])
})

test('summaryOf', () => {
  const repos = [{ repo: 'a/b', read_only: false }, { repo: 'a/c', read_only: true }]
  assert.equal(summaryOf(setupOf(node, [], repos)), '1 capability · 1 proxy · 2 repositories (1 writable)')
  assert.equal(summaryOf(setupOf(node, [], null)), '1 capability · 1 proxy · repositories not run yet')
})
