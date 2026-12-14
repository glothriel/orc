import assert from 'node:assert/strict'
import { test } from 'node:test'
import { ageLive, duration, secs, span, subscribe, ticking, took, unsubscribe } from './time.ts'

const t0 = '2026-01-01T00:00:00Z'
const at = (ms: number) => new Date(new Date(t0).getTime() + ms).toISOString()

test('secs', () => {
  assert.equal(secs(0), '0s')
  assert.equal(secs(42_900), '42s')
  assert.equal(secs(83_000), '1m 23s')
  assert.equal(secs(3599_000), '59m 59s')
  assert.equal(secs(3600_000 + 5 * 60_000), '1h 5m')
})

test('duration running ticks with seconds, finished keeps the old format', () => {
  const now = new Date(t0).getTime()
  assert.equal(duration(at(-83_000), undefined, now), '1m 23s')
  assert.equal(duration(at(-83_000), '0001-01-01T00:00:00Z', now), '1m 23s')
  assert.equal(duration(t0, at(83_000), now), '1m')
  assert.equal(duration(t0, at(42_400), now), '42s')
  assert.equal(duration(undefined, undefined, now), '')
})

test('age, span and took are unchanged', () => {
  const now = new Date(t0).getTime()
  assert.equal(ageLive(at(-83_000), now), '1m 23s')
  assert.equal(span(83_000), '1m')
  assert.equal(took(t0, at(500)), '500ms')
  assert.equal(took(t0, at(83_000)), '1m')
})

test('the interval exists only with subscribers', () => {
  const a = () => {}
  const b = () => {}
  assert.equal(ticking(), false)
  subscribe(a)
  assert.equal(ticking(), true)
  subscribe(b)
  unsubscribe(a)
  assert.equal(ticking(), true)
  unsubscribe(b)
  assert.equal(ticking(), false)
})
