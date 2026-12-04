// Graph layout with elkjs: layered top-down in definition order (an edge
// back to an earlier node is a loop), spline edges, parallel edges between
// two nodes merged into one.
import ELK, { type ElkExtendedEdge, type ElkNode } from 'elkjs/lib/elk.bundled.js'
import type { Definition } from '../api'

export const NODE_H = 30

export type Point = { x: number; y: number }
export type NodeBox = { id: string; x: number; y: number; width: number; height: number }
// LaidEdge joins two nodes through every port in ports. points are the
// start, then cubic Bézier control points and ends in threes.
export type LaidEdge = { id: string; from: string; to: string; ports: string[]; points: Point[] }
export type Layout = { width: number; height: number; nodes: NodeBox[]; edges: LaidEdge[] }

const elk = new ELK()

// nodeWidth fits the id and the ×N visit count at 12px.
export function nodeWidth(id: string): number {
  return Math.max(120, Math.round(id.length * 7.4) + 44)
}

// layoutKey changes only when the shape of the graph does.
export function layoutKey(def: Definition): string {
  return JSON.stringify([def.hash, def.nodes.map((n) => n.id), def.edges])
}

export async function layout(def: Definition): Promise<Layout> {
  const ids = new Set(def.nodes.map((n) => n.id))
  const merged = new Map<string, LaidEdge>()
  for (const e of def.edges) {
    if (!ids.has(e.from) || !ids.has(e.to)) continue
    const id = `${e.from}->${e.to}`
    const m = merged.get(id)
    if (m) m.ports.push(e.port)
    else merged.set(id, { id, from: e.from, to: e.to, ports: [e.port], points: [] })
  }
  const root: ElkNode = await elk.layout({
    id: 'root',
    layoutOptions: {
      'elk.algorithm': 'layered',
      'elk.direction': 'DOWN',
      'elk.edgeRouting': 'SPLINES',
      'elk.layered.cycleBreaking.strategy': 'MODEL_ORDER',
      'elk.layered.considerModelOrder.strategy': 'NODES_AND_EDGES',
      'elk.layered.nodePlacement.strategy': 'NETWORK_SIMPLEX',
      'elk.layered.spacing.nodeNodeBetweenLayers': '26',
      'elk.spacing.nodeNode': '28',
      'elk.spacing.edgeNode': '14',
      'elk.spacing.edgeEdge': '8',
      'elk.padding': '[top=16,left=16,bottom=16,right=16]',
    },
    children: def.nodes.map((n): ElkNode => ({ id: n.id, width: nodeWidth(n.id), height: NODE_H })),
    edges: [...merged.values()].map((e): ElkExtendedEdge => ({ id: e.id, sources: [e.from], targets: [e.to] })),
  })
  const nodes = (root.children ?? []).map((c) => ({ id: c.id, x: c.x ?? 0, y: c.y ?? 0, width: c.width ?? 0, height: c.height ?? NODE_H }))
  for (const e of root.edges ?? []) {
    const m = merged.get(e.id)
    const s = e.sections?.[0]
    if (m && s) m.points = [s.startPoint, ...(s.bendPoints ?? []), s.endPoint]
  }
  return { width: root.width ?? 0, height: root.height ?? 0, nodes, edges: [...merged.values()] }
}
