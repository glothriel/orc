import assert from 'node:assert/strict'
import { test } from 'node:test'
import { nextOpen } from './menu.ts'

test('toggle opens a closed menu and closes an open one', () => {
  assert.equal(nextOpen(false, 'toggle'), true)
  assert.equal(nextOpen(true, 'toggle'), false)
})

test('escape, outside and select close, and keep a closed menu closed', () => {
  for (const e of ['escape', 'outside', 'select'] as const) {
    assert.equal(nextOpen(true, e), false)
    assert.equal(nextOpen(false, e), false)
  }
})
