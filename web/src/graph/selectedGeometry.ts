// Geometry of the pills of the selected node: an overlay drawn over the
// finished layout, so selecting triggers no layout. Every port is a pill below
// the node that owns it, joined to the node by a leg; the paths of the edges of
// the selected node start at the pills. Free of React so it can be tested.
import type { DefEdge, DefNode } from '../api.ts'
import type { LaidEdge, NodeBox, Point } from './layout.ts'

// PILL_ROW is the height the layout reserves below every layer for a row of pills.
export const PILL_ROW = 40
export const PILL_H = 20
// LEG_H is the distance between the bottom of an owner and the top of its pills.
export const LEG_H = 16
const PILL_GAP = 8 // between the pills of one owner
const OWNER_GAP = 12 // between the rows of two owners of one layer
const MARGIN = 4 // between a pill and the edge of the svg

export type Owner = { id: string; ports: string[] }

// owners lists the nodes that show pills: the selected node with all its ports,
// then the senders of its incoming edges with the ports that lead to it.
export function owners(selected: DefNode, edges: DefEdge[]): Owner[] {
  const out: Owner[] = [{ id: selected.id, ports: [...selected.ports] }]
  for (const e of edges) {
    if (e.to !== selected.id) continue
    let o = out.find((x) => x.id === e.from)
    if (!o) out.push((o = { id: e.from, ports: [] }))
    if (!o.ports.includes(e.port)) o.ports.push(e.port)
  }
  return out
}

export const pillWidth = (text: string): number => Math.round(text.length * 6.2) + 16

export type Pill = {
  key: string // <node>:<port>, the tooltip
  owner: string
  port: string
  x: number
  y: number
  w: number
  h: number
  ax: number // where the leg leaves the owner, on its bottom face
  ay: number
}
export type Extents = { left: number; right: number; bottom: number }
export type Pills = { pills: Pill[]; extents: Extents }

type Row = { box: NodeBox; ports: string[]; total: number }

// pillRows puts one row of pills below each owner, centred under it. The rows
// of the owners of one layer are packed left to right, each shifted right only
// as far as needed not to overlap the one before. extents is how far they
// reach beyond the layout.
export function pillRows(lay: { width: number; height: number; nodes: NodeBox[] }, list: Owner[]): Pills {
  const rows: Row[] = []
  for (const o of list) {
    const box = lay.nodes.find((b) => b.id === o.id)
    if (!box || o.ports.length === 0) continue
    const total = o.ports.reduce((s, p) => s + pillWidth(p), 0) + PILL_GAP * (o.ports.length - 1)
    rows.push({ box, ports: o.ports, total })
  }
  rows.sort((a, b) => a.box.y - b.box.y)
  // a layer: owners whose boxes overlap vertically
  const layers: Row[][] = []
  let bottom = -Infinity
  for (const r of rows) {
    if (layers.length && r.box.y < bottom) {
      layers[layers.length - 1].push(r)
      bottom = Math.max(bottom, r.box.y + r.box.height)
    } else {
      layers.push([r])
      bottom = r.box.y + r.box.height
    }
  }
  const pills: Pill[] = []
  for (const layer of layers) {
    const y = Math.max(...layer.map((r) => r.box.y + r.box.height)) + LEG_H
    layer.sort((a, b) => a.box.x + a.box.width / 2 - a.total / 2 - (b.box.x + b.box.width / 2 - b.total / 2))
    let end = -Infinity
    for (const r of layer) {
      const ax = r.box.x + r.box.width / 2
      let x = Math.max(ax - r.total / 2, end + OWNER_GAP)
      for (const port of r.ports) {
        const w = pillWidth(port)
        pills.push({ key: `${r.box.id}:${port}`, owner: r.box.id, port, x, y, w, h: PILL_H, ax, ay: r.box.y + r.box.height })
        x += w + PILL_GAP
      }
      end = x - PILL_GAP
    }
  }
  const extents: Extents = { left: 0, right: 0, bottom: 0 }
  for (const p of pills) {
    extents.left = Math.max(extents.left, MARGIN - p.x)
    extents.right = Math.max(extents.right, p.x + p.w + MARGIN - lay.width)
    extents.bottom = Math.max(extents.bottom, p.y + p.h + MARGIN - lay.height)
  }
  return { pills, extents }
}

const SIDE = 40 // how far past the owner's side a path goes round it

// reanchor gives the path of one port of an edge from its pill: a cubic from
// the pill's bottom, leaving downward, to the end the layout gave the edge,
// keeping its last control point. When the layout did not start the edge on the
// owner's bottom face (a loop, an edge within a layer) the first control point
// moves sideways past the owner's side that faces the target.
export function reanchor(edge: LaidEdge, owner: NodeBox, pill: Pill): Point[] {
  const ps = edge.points
  const end = ps[ps.length - 1]
  const start = { x: pill.x + pill.w / 2, y: pill.y + pill.h }
  const c2 = ps.length >= 4 ? ps[ps.length - 2] : { x: end.x, y: end.y - 30 }
  const d = Math.max(24, Math.abs(end.y - start.y) / 3)
  let c1 = { x: start.x, y: start.y + d }
  const onBottom = Math.abs(ps[0].y - (owner.y + owner.height)) < 2
  if (!onBottom) {
    const right = end.x >= owner.x + owner.width / 2
    c1 = { x: right ? Math.max(start.x, owner.x + owner.width) + SIDE : Math.min(start.x, owner.x) - SIDE, y: start.y + d }
  }
  return [start, c1, c2, end]
}
