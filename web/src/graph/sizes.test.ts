import assert from 'node:assert/strict'
import { test } from 'node:test'
import type { WorkflowRunDetail } from '../api.ts'
import { workflow } from '../mock/data.ts'
import { layoutKey } from './layout.ts'
import { NODE_H, nodeSizes, nodeWidth } from './sizes.ts'

const detail = { workflow, maps: [], node_runs: [] } as unknown as WorkflowRunDetail

test('nodeSizes gives every node but a map its width and the node height', () => {
  const sizes = nodeSizes(detail)
  assert.equal(sizes.size, workflow.nodes.length)
  for (const n of workflow.nodes.filter((x) => x.type !== 'map')) assert.deepEqual(sizes.get(n.id), { width: nodeWidth(n.id), height: NODE_H })
})

test('nodeWidth: at least 120, grows with the id', () => {
  assert.equal(nodeWidth('a'), 120)
  assert.ok(nodeWidth('a-very-long-node-identifier') > 120)
})

test('layoutKey: same shape and sizes, same key; another size, another key', () => {
  const a = nodeSizes(detail)
  assert.equal(layoutKey(workflow, a), layoutKey(workflow, nodeSizes(detail)))
  const b = new Map(a)
  b.set('develop', { width: 300, height: 90 })
  assert.notEqual(layoutKey(workflow, a), layoutKey(workflow, b))
})

test('a map node size depends on the item count only', async () => {
  const { mapSize } = await import('./sizeMap.ts')
  const node = { id: 'm', type: 'map', ports: [] }
  const base = { width: 120, height: 30 }
  const mk = (n: number, status: string) => ({ node: 'm', run: 'r', items: Array.from({ length: n }, (_, i) => ({ key: `k${i}`, needs: [], status })) })
  assert.deepEqual(mapSize(node, mk(30, 'done'), base), mapSize(node, mk(30, 'failed'), base))
  assert.equal(mapSize(node, mk(30, 'done'), base).mode, 'cells')
  assert.equal(mapSize(node, mk(51, 'done'), base).mode, 'counts')
  assert.equal(mapSize(node, undefined, base).mode, 'counts')
  assert.deepEqual(mapSize({ ...node, type: 'shell' }, mk(30, 'done'), base), base)
})
