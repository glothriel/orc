// Graph layout with elkjs: layered top-down in workflow order (an edge
// back to an earlier node is a loop), spline edges, parallel edges between
// two nodes merged into one.
import type { ElkExtendedEdge, ElkNode } from 'elkjs/lib/elk.bundled.js'
import type { DefEdge, Workflow } from '../api.ts'
import { PILL_ROW } from './selectedGeometry.ts'
import { NODE_H, type NodeSize } from './sizes.ts'

export type Point = { x: number; y: number }
export type NodeBox = { id: string; x: number; y: number; width: number; height: number }
// LaidEdge joins two nodes through every port in ports. points are the
// start, then cubic Bézier control points and ends in threes.
export type LaidEdge = { id: string; from: string; to: string; ports: string[]; points: Point[] }
export type Layout = { width: number; height: number; nodes: NodeBox[]; edges: LaidEdge[]; collapsed: DefEdge[] }

export const COLLAPSE_MIN = 5

// collapsedEdges are the default edges (port and target of defaults.on) of
// every target that at least COLLAPSE_MIN distinct nodes have them to; they
// are left out of the layout.
export function collapsedEdges(def: Workflow): DefEdge[] {
  const on = def.defaults?.on
  if (!on) return []
  const isDef = (e: DefEdge) => on[e.port] === e.to
  const srcs = new Map<string, Set<string>>()
  for (const e of def.edges) {
    if (!isDef(e)) continue
    const s = srcs.get(e.to) ?? new Set<string>()
    s.add(e.from)
    srcs.set(e.to, s)
  }
  return def.edges.filter((e) => isDef(e) && srcs.get(e.to)!.size >= COLLAPSE_MIN)
}

// The ELK graph is laid out in a Web Worker (layout.worker.ts), off the
// main thread; the worker is created on the first layout.
let worker: Worker | undefined
let nextId = 0
const pending = new Map<number, { resolve: (r: ElkNode) => void; reject: (e: Error) => void }>()

function failAll(err: Error) {
  worker?.terminate()
  worker = undefined
  for (const p of pending.values()) p.reject(err)
  pending.clear()
}

function runElk(graph: ElkNode): Promise<ElkNode> {
  if (!worker) {
    const w = new Worker(new URL('./layout.worker.ts', import.meta.url), { type: 'module' })
    w.onmessage = (ev: MessageEvent<{ id: number; result?: ElkNode; error?: string }>) => {
      const p = pending.get(ev.data.id)
      if (!p) return
      pending.delete(ev.data.id)
      if (ev.data.error !== undefined) p.reject(new Error(ev.data.error))
      else p.resolve(ev.data.result!)
    }
    w.onerror = (ev) => failAll(new Error(ev.message || 'layout worker failed'))
    w.onmessageerror = () => failAll(new Error('layout worker message failed'))
    worker = w
  }
  const id = nextId++
  return new Promise((resolve, reject) => {
    pending.set(id, { resolve, reject })
    worker!.postMessage({ id, graph })
  })
}

// layoutKey changes only when the shape of the graph or a size does.
export function layoutKey(def: Workflow, sizes: Map<string, NodeSize>): string {
  return JSON.stringify([def.hash, def.nodes.map((n) => n.id), def.edges, def.defaults?.on, [...sizes], PILL_ROW])
}

const CACHE_MAX = 20
const cache = new Map<string, Layout>()

export async function layout(def: Workflow, sizes: Map<string, NodeSize>): Promise<Layout> {
  const key = layoutKey(def, sizes)
  const hit = cache.get(key)
  if (hit) {
    cache.delete(key)
    cache.set(key, hit)
    return hit
  }
  const lay = await compute(def, sizes)
  cache.set(key, lay)
  if (cache.size > CACHE_MAX) cache.delete(cache.keys().next().value!)
  return lay
}

async function compute(def: Workflow, sizes: Map<string, NodeSize>): Promise<Layout> {
  const collapsed = collapsedEdges(def)
  const { graph, merged } = elkGraph(def, sizes, collapsed)
  const root = await runElk(graph)
  const nodes = (root.children ?? []).map((c) => ({ id: c.id, x: c.x ?? 0, y: c.y ?? 0, width: c.width ?? 0, height: c.height ?? NODE_H }))
  for (const e of root.edges ?? []) {
    const m = merged.get(e.id)
    const s = e.sections?.[0]
    if (m && s) m.points = [s.startPoint, ...(s.bendPoints ?? []), s.endPoint]
  }
  return { width: root.width ?? 0, height: root.height ?? 0, nodes, edges: [...merged.values()], collapsed }
}

// elkGraph is the graph ELK lays out, without the collapsed edges, and the
// merged edges by id.
export function elkGraph(def: Workflow, sizes: Map<string, NodeSize>, collapsed: DefEdge[]): { graph: ElkNode; merged: Map<string, LaidEdge> } {
  const left = new Set(collapsed)
  const ids = new Set(def.nodes.map((n) => n.id))
  const merged = new Map<string, LaidEdge>()
  for (const e of def.edges) {
    if (left.has(e)) continue
    if (!ids.has(e.from) || !ids.has(e.to)) continue
    const id = `${e.from}->${e.to}`
    const m = merged.get(id)
    if (m) m.ports.push(e.port)
    else merged.set(id, { id, from: e.from, to: e.to, ports: [e.port], points: [] })
  }
  const graph: ElkNode = {
    id: 'root',
    layoutOptions: {
      'elk.algorithm': 'layered',
      'elk.direction': 'DOWN',
      'elk.edgeRouting': 'SPLINES',
      'elk.layered.cycleBreaking.strategy': 'MODEL_ORDER',
      'elk.layered.considerModelOrder.strategy': 'NODES_AND_EDGES',
      'elk.layered.nodePlacement.strategy': 'NETWORK_SIMPLEX',
      // a row of pills fits in every gap, and below the last layer
      'elk.layered.spacing.nodeNodeBetweenLayers': String(56 + PILL_ROW),
      'elk.spacing.nodeNode': '28',
      'elk.spacing.edgeNode': '14',
      'elk.spacing.edgeEdge': '8',
      'elk.padding': `[top=16,left=16,bottom=${16 + PILL_ROW},right=16]`,
    },
    children: def.nodes.map((n): ElkNode => ({ id: n.id, ...(sizes.get(n.id) ?? { width: 120, height: NODE_H }) })),
    edges: [...merged.values()].map((e): ElkExtendedEdge => ({ id: e.id, sources: [e.from], targets: [e.to] })),
  }
  return { graph, merged }
}
