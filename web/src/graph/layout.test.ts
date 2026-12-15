import assert from 'node:assert/strict'
import { test } from 'node:test'
import type { DefEdge, Workflow } from '../api.ts'
import { collapsedEdges, elkGraph, layoutKey } from './layout.ts'

const wf = (edges: DefEdge[], on?: Record<string, string>): Workflow => ({
  name: 'w',
  hash: 'h',
  nodes: [...new Set(edges.flatMap((e) => [e.from, e.to]))].map((id) => ({ id, type: 'shell' })) as Workflow['nodes'],
  edges,
  ...(on ? { defaults: { on } } : {}),
})
const fan = (n: number, port: string, to: string, prefix = 's'): DefEdge[] => Array.from({ length: n }, (_, i) => ({ from: `${prefix}${i}`, port, to }))

test('collapsedEdges: 5 distinct sources collapse, 4 do not, any names', () => {
  assert.equal(collapsedEdges(wf(fan(5, 'fail', 'bail'), { fail: 'bail' })).length, 5)
  assert.equal(collapsedEdges(wf(fan(4, 'fail', 'bail'), { fail: 'bail' })).length, 0)
})

test('collapsedEdges: a target is judged on its own', () => {
  const edges = [...fan(5, 'fail', 'a'), ...fan(4, 'bad', 'b', 't')]
  const got = collapsedEdges(wf(edges, { fail: 'a', bad: 'b' }))
  assert.deepEqual(got, edges.slice(0, 5))
})

test('collapsedEdges keeps other ports and targets, and counts distinct sources', () => {
  const edges = [...fan(5, 'fail', 'x'), { from: 's0', port: 'next', to: 'x' }, { from: 's1', port: 'fail', to: 'y' }]
  const got = collapsedEdges(wf(edges, { fail: 'x' }))
  assert.deepEqual(got, edges.slice(0, 5))
  const dup = [...fan(4, 'fail', 'x'), { from: 's0', port: 'fail', to: 'x' }]
  assert.equal(collapsedEdges(wf(dup, { fail: 'x' })).length, 0)
})

test('collapsedEdges without defaults is empty', () => {
  assert.deepEqual(collapsedEdges(wf(fan(9, 'fail', 'x'))), [])
})

test('elkGraph leaves out the collapsed edges and keeps the other ports of a merged edge', () => {
  const edges = [...fan(5, 'fail', 'x'), { from: 's0', port: 'next', to: 'x' }]
  const def = wf(edges, { fail: 'x' })
  const { graph, merged } = elkGraph(def, new Map(), collapsedEdges(def))
  assert.deepEqual(graph.edges?.map((e) => e.id), ['s0->x'])
  assert.deepEqual(merged.get('s0->x')?.ports, ['next'])
})

test('elkGraph without defaults keeps every edge', () => {
  const def = wf(fan(5, 'fail', 'x'))
  assert.equal(elkGraph(def, new Map(), collapsedEdges(def)).graph.edges?.length, 5)
})

test('layoutKey includes defaults.on', () => {
  const edges = fan(5, 'fail', 'x')
  assert.notEqual(layoutKey(wf(edges, { fail: 'x' }), new Map()), layoutKey(wf(edges), new Map()))
})
