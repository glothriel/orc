import assert from 'node:assert/strict'
import { test } from 'node:test'
import type { AsyncChild } from './api.ts'
import { asyncState } from './attention.ts'

const child = (status: string, extra: Partial<AsyncChild> = {}): AsyncChild => ({
  node: 'review', node_run: 1, child_id: 'c', status, created_at: '', updated_at: '', inline: true, ...extra,
})

test('asyncState: attention while running, status once ended', () => {
  assert.equal(asyncState(child('running', { attention: { state: 'waiting' } })), 'waiting')
  assert.equal(asyncState(child('running')), 'running')
  assert.equal(asyncState(child('failed', { attention: { state: 'working' } })), 'failed')
  assert.equal(asyncState(child('done')), 'done')
})
