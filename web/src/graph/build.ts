// Turns an instance detail and a layout into React Flow nodes and edges.
import { MarkerType, type Edge, type Node } from '@xyflow/react'
import type { InstanceDetail, NodeRun } from '../api'
import { type Layout, NODE_H, NODE_W, itemId } from './layout'
import { visitInfo } from './visits'
import { GroupNodeView, ItemNodeView, StackNodeView, StepNodeView } from './nodes'

export const nodeTypes = {
  step: StepNodeView,
  stack: StackNodeView,
  mapgroup: GroupNodeView,
  item: ItemNodeView,
}

// lastRuns returns the last visit of every node.
export function lastRuns(runs: NodeRun[]): Map<string, NodeRun> {
  const out = new Map<string, NodeRun>()
  for (const r of runs) {
    const prev = out.get(r.node)
    if (!prev || r.visit >= prev.visit) out.set(r.node, r)
  }
  return out
}

export function buildGraph(d: InstanceDetail, lay: Layout, selected: string | null): { nodes: Node[]; edges: Edge[] } {
  const last = lastRuns(d.node_runs)
  const maps = new Map(d.maps.filter((m) => m.items.length > 0).map((m) => [m.node, m]))
  const visits = d.state?.visits ?? {}
  const budgets = d.state?.budgets ?? {}
  const ports = d.state?.ports ?? {}
  const current = d.instance.status === 'running' ? d.state?.node : undefined
  const info = visitInfo(d)
  const nodes: Node[] = []
  const edges: Edge[] = []

  for (const n of d.definition.nodes) {
    const box = lay[n.id] ?? { x: 0, y: 0, width: NODE_W, height: NODE_H }
    const base = {
      label: n.id,
      kind: n.type,
      status: last.get(n.id)?.status ?? 'none',
      visits: visits[n.id] ?? 0,
      budget: n.budget ? `${budgets[n.budget] ?? 0}/${n.budget_max ?? '?'}` : undefined,
      current: n.id === current,
      attention: n.id === current ? info.attention : undefined,
      blocking: n.id === info.failed,
      dimmed: !info.visited.has(n.id),
      recovered: info.recovered.get(n.id) ?? 0,
    }
    const run = typeof n.attrs?.run === 'string' ? n.attrs.run : ''
    const m = maps.get(n.id)
    const common = { id: n.id, position: { x: box.x, y: box.y }, selected: n.id === selected }
    if (n.type === 'map' && m) {
      nodes.push({
        ...common,
        type: 'mapgroup',
        style: { width: box.width, height: box.height },
        data: { ...base, run: m.run || run, done: m.items.filter((i) => i.status === 'done').length, total: m.items.length },
      })
      const keys = new Set(m.items.map((i) => i.key))
      for (const it of m.items) {
        const id = itemId(n.id, it.key)
        const ib = lay[id] ?? { x: 0, y: 0 }
        nodes.push({
          id,
          type: 'item',
          parentId: n.id,
          extent: 'parent',
          position: { x: ib.x, y: ib.y },
          data: { label: it.key, status: it.status, group: it.group, attempt: it.attempt, child: it.child_id },
        })
        for (const need of it.needs.filter((k) => keys.has(k))) {
          edges.push({
            id: `${n.id}::${need}->${it.key}`,
            source: itemId(n.id, need),
            target: id,
            className: 'needs',
            markerEnd: { type: MarkerType.ArrowClosed },
            zIndex: 1,
          })
        }
      }
    } else if (n.type === 'map') {
      nodes.push({ ...common, type: 'stack', data: { ...base, run } })
    } else {
      nodes.push({ ...common, type: 'step', data: base })
    }
  }

  const ids = new Set(d.definition.nodes.map((n) => n.id))
  for (const e of d.definition.edges) {
    if (!ids.has(e.from) || !ids.has(e.to)) continue
    const taken = info.taken.has(`${e.from}:${e.port}`) || ports[e.from] === e.port
    edges.push({
      id: `${e.from}:${e.port}`,
      source: e.from,
      target: e.to,
      label: e.port,
      className: taken ? 'taken' : 'untaken',
      markerEnd: { type: MarkerType.ArrowClosed },
      style: taken ? { strokeWidth: 3 } : { strokeDasharray: '5 4' },
      labelStyle: taken ? { fontWeight: 700 } : undefined,
    })
  }
  return { nodes, edges }
}
