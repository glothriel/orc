import assert from 'node:assert/strict'
import { test } from 'node:test'
import type { AsyncChild, WorkflowRunDetail } from '../api.ts'
import { asyncDots, nodeRunInfo } from './nodeRuns.ts'

const kid = (node: string, n: number, status: string): AsyncChild => ({
  node, node_run: n, child_id: 'c' + n, status, created_at: '', updated_at: '', inline: true,
})

const detail = (asyncs: AsyncChild[]) =>
  ({
    workflow_run: { status: 'running' },
    workflow: { nodes: [{ id: 'a', type: 'async' }, { id: 's', type: 'shell' }] },
    node_runs: [],
    asyncs,
  }) as unknown as WorkflowRunDetail

test('asyncChildren: only async nodes, oldest first, by state', () => {
  const { nodes } = nodeRunInfo(detail([kid('a', 2, 'failed'), kid('a', 1, 'done'), kid('s', 1, 'done')]))
  assert.deepEqual(nodes.get('a')?.asyncChildren, ['done', 'failed'])
  assert.equal(nodes.get('s')?.asyncChildren, undefined)
})

test('asyncChildren: an async node never run has none', () => {
  assert.deepEqual(nodeRunInfo(detail([])).nodes.get('a')?.asyncChildren, [])
})

test('asyncDots: one gray dot when never run, at most 8 then +N', () => {
  assert.deepEqual(asyncDots([]), { shown: ['none'], more: 0 })
  assert.equal(asyncDots(Array(8).fill('done')).more, 0)
  const d = asyncDots(Array(10).fill('done'))
  assert.equal(d.shown.length, 8)
  assert.equal(d.more, 2)
})

const queuedDetail = (status: string, concurrency?: number) =>
  ({
    workflow_run: { status },
    workflow: { nodes: [{ id: 'a', type: 'async', attrs: concurrency ? { concurrency } : {} }] },
    node_runs: [1, 2, 3].map((number) => ({ node: 'a', number, port: 'started', status: 'done' })),
    asyncs: [kid('a', 2, 'running')],
  }) as unknown as WorkflowRunDetail

test('asyncChildren: queued in node run order for a node with concurrency', () => {
  assert.deepEqual(nodeRunInfo(queuedDetail('running', 1)).nodes.get('a')?.asyncChildren, ['queued', 'running', 'queued'])
})

test('asyncChildren: no queued without concurrency or once the workflow run ended', () => {
  assert.deepEqual(nodeRunInfo(queuedDetail('running')).nodes.get('a')?.asyncChildren, ['running'])
  assert.deepEqual(nodeRunInfo(queuedDetail('done', 1)).nodes.get('a')?.asyncChildren, ['running'])
})
