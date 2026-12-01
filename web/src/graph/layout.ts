// Graph layout with elkjs (layered, DOWN). Expanded map nodes are nested
// graphs laid out inside their group.
import ELK, { type ElkNode, type ElkExtendedEdge } from 'elkjs/lib/elk.bundled.js'
import type { Definition, MapExpansion } from '../api'

export const NODE_W = 190
export const NODE_H = 62
export const ITEM_W = 140
export const ITEM_H = 44
export const GROUP_HEADER = 40

export type Box = { x: number; y: number; width: number; height: number }

// Layout maps a React Flow node id to its box (relative to its parent).
export type Layout = Record<string, Box>

export const itemId = (mapNode: string, key: string) => `${mapNode}::${key}`

const elk = new ELK()

const layered = {
  'elk.algorithm': 'layered',
  'elk.direction': 'DOWN',
  'elk.layered.spacing.nodeNodeBetweenLayers': '60',
  'elk.spacing.nodeNode': '40',
  'elk.edgeLabels.inline': 'true',
}

// structureKey changes only when the shape of the graph changes, so the
// layout is not recomputed on status updates.
export function structureKey(def: Definition, maps: MapExpansion[]): string {
  return JSON.stringify([
    def.hash,
    def.edges,
    maps.map((m) => [m.node, m.items.map((i) => [i.key, i.needs, i.group ?? ''])]),
  ])
}

export async function layout(def: Definition, maps: MapExpansion[]): Promise<Layout> {
  const expanded = new Map(maps.filter((m) => m.items.length > 0).map((m) => [m.node, m]))
  const children: ElkNode[] = def.nodes.map((n) => {
    const m = expanded.get(n.id)
    if (!m) return { id: n.id, width: NODE_W, height: NODE_H }
    const keys = new Set(m.items.map((i) => i.key))
    return {
      id: n.id,
      layoutOptions: { ...layered, 'elk.padding': `[top=${GROUP_HEADER},left=16,bottom=16,right=16]` },
      children: m.items.map((i) => ({ id: itemId(n.id, i.key), width: ITEM_W, height: ITEM_H })),
      edges: m.items.flatMap((i) =>
        i.needs
          .filter((k) => keys.has(k))
          .map((k): ElkExtendedEdge => ({ id: `${n.id}::${k}->${i.key}`, sources: [itemId(n.id, k)], targets: [itemId(n.id, i.key)] })),
      ),
    }
  })
  const ids = new Set(def.nodes.map((n) => n.id))
  const edges: ElkExtendedEdge[] = def.edges
    .filter((e) => ids.has(e.from) && ids.has(e.to))
    .map((e) => ({
      id: `${e.from}:${e.port}`,
      sources: [e.from],
      targets: [e.to],
      labels: [{ text: e.port, width: e.port.length * 7 + 8, height: 16 }],
    }))
  const root = await elk.layout({
    id: 'root',
    layoutOptions: { ...layered, 'elk.hierarchyHandling': 'SEPARATE_CHILDREN' },
    children,
    edges,
  })
  const out: Layout = {}
  const walk = (n: ElkNode) => {
    for (const c of n.children ?? []) {
      out[c.id] = { x: c.x ?? 0, y: c.y ?? 0, width: c.width ?? NODE_W, height: c.height ?? NODE_H }
      walk(c)
    }
  }
  walk(root)
  return out
}
