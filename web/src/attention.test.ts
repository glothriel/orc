import assert from 'node:assert/strict'
import { test } from 'node:test'
import type { AsyncChild, WorkflowRunDetail } from './api.ts'
import { asyncState, queuedAsyncRuns } from './attention.ts'

const child = (status: string, extra: Partial<AsyncChild> = {}): AsyncChild => ({
  node: 'review', node_run: 1, child_id: 'c', status, created_at: '', updated_at: '', inline: true, ...extra,
})

test('asyncState: attention while running, status once ended', () => {
  assert.equal(asyncState(child('running', { attention: { state: 'waiting' } })), 'waiting')
  assert.equal(asyncState(child('running')), 'running')
  assert.equal(asyncState(child('failed', { attention: { state: 'working' } })), 'failed')
  assert.equal(asyncState(child('done')), 'done')
})

test('queuedAsyncRuns: started without child record, only while running, only with concurrency', () => {
  const d = (status: string) => ({ workflow_run: { status }, node_runs: [{ node: 'a', number: 1, port: 'started' }, { node: 'a', number: 2, port: 'started' }, { node: 'a', number: 3 }], asyncs: [child('running', { node: 'a', node_run: 1 })] }) as unknown as WorkflowRunDetail
  const n = { id: 'a', type: 'async', attrs: { concurrency: 1 } }
  assert.deepEqual(queuedAsyncRuns(d('running'), n).map((r) => r.number), [2])
  assert.deepEqual(queuedAsyncRuns(d('done'), n), [])
  assert.deepEqual(queuedAsyncRuns(d('running'), { id: 'a', type: 'async' }), [])
})
