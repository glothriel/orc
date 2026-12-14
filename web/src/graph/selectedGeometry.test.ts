import assert from 'node:assert/strict'
import { test } from 'node:test'
import type { DefNode } from '../api.ts'
import type { LaidEdge, NodeBox, Point } from './layout.ts'
import { PILL_ROW, type Pill, owners, pillRows, reanchor } from './selectedGeometry.ts'

const node = (id: string, ports: string[]): DefNode => ({ id, type: 'shell', ports }) as DefNode
const box = (id: string, x: number, y: number, width = 120, height = 30): NodeBox => ({ id, x, y, width, height })
const GAP = 56 + PILL_ROW
const lay = (nodes: NodeBox[]) => ({ width: 400, height: 300, nodes })
const overlap = (a: { x: number; y: number; w: number; h: number }, b: { x: number; y: number; w: number; h: number }) =>
  a.x < b.x + b.w && b.x < a.x + a.w && a.y < b.y + b.h && b.y < a.y + a.h
const rect = (b: NodeBox) => ({ x: b.x, y: b.y, w: b.width, h: b.height })

test('owners: the selected node with all ports, senders with the ports to it', () => {
  const edges = [
    { from: 'a', port: 'ok', to: 'n' },
    { from: 'a', port: 'ok', to: 'n' },
    { from: 'a', port: 'warn', to: 'n' },
    { from: 'a', port: 'skip', to: 'z' },
    { from: 'b', port: 'no', to: 'n' },
    { from: 'n', port: 'ok', to: 'c' },
  ]
  assert.deepEqual(owners(node('n', ['ok', 'bad']), edges), [
    { id: 'n', ports: ['ok', 'bad'] },
    { id: 'a', ports: ['ok', 'warn'] },
    { id: 'b', ports: ['no'] },
  ])
})

test('a wait node shows one pill per event type and timeout, below it', () => {
  const n = box('w', 100, 50)
  const { pills } = pillRows(lay([n]), owners(node('w', ['github:pull_request_review', 'github:issue_comment', 'timeout']), []))
  assert.equal(pills.length, 3)
  assert.deepEqual(pills.map((p) => p.port), ['github:pull_request_review', 'github:issue_comment', 'timeout'])
  assert.equal(pills[0].key, 'w:github:pull_request_review')
  for (const p of pills) assert.ok(p.y >= n.y + n.height)
})

test('a row is centred under its owner', () => {
  const n = box('n', 100, 50)
  const { pills } = pillRows(lay([n]), [{ id: 'n', ports: ['ok'] }])
  assert.equal(pills[0].x + pills[0].w / 2, 160)
  assert.equal(pills[0].ax, 160)
  assert.equal(pills[0].ay, 80)
})

test('rows of one layer do not overlap after packing, rows of two layers are apart', () => {
  const nodes = [box('a', 0, 0, 60), box('b', 70, 0, 60), box('c', 140, 0, 60), box('d', 70, 30 + GAP, 60)]
  const ports = ['aaaaaaaa', 'bbbbbbbb', 'cccccccc']
  const { pills } = pillRows(lay(nodes), nodes.map((n) => ({ id: n.id, ports })))
  for (let i = 0; i < pills.length; i++)
    for (let j = i + 1; j < pills.length; j++) assert.ok(!overlap(pills[i], pills[j]), `${pills[i].key} ${pills[j].key}`)
  const ys = new Set(pills.filter((p) => p.owner !== 'd').map((p) => p.y))
  assert.equal(ys.size, 1)
})

test('no pill is in a node box of a layout with the gap', () => {
  const nodes = [box('a', 0, 0), box('b', 130, 0), box('c', 40, 30 + GAP), box('d', 200, 30 + GAP)]
  const { pills } = pillRows(lay(nodes), nodes.map((n) => ({ id: n.id, ports: ['one', 'two', 'three'] })))
  for (const p of pills) for (const n of nodes) assert.ok(!overlap(p, rect(n)), `${p.key} in ${n.id}`)
})

test('extents: how far the pills reach beyond the layout', () => {
  const l = { width: 200, height: 100, nodes: [box('a', 0, 0, 40), box('b', 170, 60, 30)] }
  const { pills, extents } = pillRows(l, [
    { id: 'a', ports: ['aaaaaaaaaa', 'bbbbbbbbbb'] },
    { id: 'b', ports: ['cccccccccc', 'dddddddddd'] },
  ])
  assert.ok(extents.left > 0)
  assert.ok(extents.right > 0)
  assert.ok(extents.bottom > 0)
  for (const p of pills) {
    assert.ok(p.x + extents.left >= 0)
    assert.ok(p.x + p.w <= l.width + extents.right)
    assert.ok(p.y + p.h <= l.height + extents.bottom)
  }
  const none = pillRows(lay([box('a', 100, 0)]), [{ id: 'a', ports: ['ok'] }]).extents
  assert.deepEqual(none, { left: 0, right: 0, bottom: 0 })
})

const edge = (from: string, to: string, ports: string[], points: Point[]): LaidEdge => ({ id: `${from}->${to}`, from, to, ports, points })

test('a sender with several ports to the selected node: one path per port, each from its pill', () => {
  const a = box('a', 100, 0)
  const e = edge('a', 'n', ['ok', 'warn'], [{ x: 160, y: 30 }, { x: 160, y: 60 }, { x: 160, y: 100 }, { x: 160, y: 130 }])
  const { pills } = pillRows(lay([a, box('n', 100, 30 + GAP)]), owners(node('n', []), [{ from: 'a', port: 'ok', to: 'n' }, { from: 'a', port: 'warn', to: 'n' }]))
  const starts = e.ports.map((port) => reanchor(e, a, pills.find((p) => p.key === `a:${port}`)!)[0])
  assert.notDeepEqual(starts[0], starts[1])
  for (const [i, port] of e.ports.entries()) {
    const p = pills.find((x) => x.key === `a:${port}`)!
    assert.deepEqual(starts[i], { x: p.x + p.w / 2, y: p.y + p.h })
  }
})

test('reanchor keeps the last control point and the end, leaves downward', () => {
  const a = box('a', 100, 0)
  const e = edge('a', 'n', ['ok'], [{ x: 160, y: 30 }, { x: 150, y: 60 }, { x: 170, y: 100 }, { x: 160, y: 130 }])
  const pill = pillRows(lay([a]), [{ id: 'a', ports: ['ok'] }]).pills[0]
  const ps = reanchor(e, a, pill)
  assert.equal(ps.length, 4)
  assert.deepEqual(ps[2], e.points[2])
  assert.deepEqual(ps[3], e.points[3])
  assert.equal(ps[1].x, ps[0].x)
  assert.ok(ps[1].y > ps[0].y)
  assert.deepEqual(e.points[0], { x: 160, y: 30 })
})

// bezier samples the cubic of the points
function bezier(ps: Point[]): Point[] {
  const out: Point[] = []
  for (let i = 0; i <= 40; i++) {
    const t = i / 40
    const u = 1 - t
    out.push({
      x: u * u * u * ps[0].x + 3 * u * u * t * ps[1].x + 3 * u * t * t * ps[2].x + t * t * t * ps[3].x,
      y: u * u * u * ps[0].y + 3 * u * u * t * ps[1].y + 3 * u * t * t * ps[2].y + t * t * t * ps[3].y,
    })
  }
  return out
}
const inside = (p: Point, b: NodeBox) => p.x > b.x && p.x < b.x + b.width && p.y > b.y && p.y < b.y + b.height

test('a loop avoids the owner box and moves the first control point past its side', () => {
  const target = box('t', 100, 0)
  const owner = box('o', 100, 30 + GAP)
  // laid out from the left face of the owner up to the top of the target's side
  const loop = edge('o', 't', ['fail'], [{ x: 100, y: owner.y + 15 }, { x: 60, y: owner.y + 15 }, { x: 60, y: 40 }, { x: 100, y: 15 }])
  const pill = pillRows(lay([target, owner]), [{ id: 'o', ports: ['fail'] }]).pills[0]
  const ps = reanchor(loop, owner, pill)
  assert.ok(ps[1].x < owner.x)
  for (const p of bezier(ps)) assert.ok(!inside(p, owner), `${p.x},${p.y} in owner`)
})

test('a same-layer edge avoids the owner box', () => {
  const owner = box('o', 100, 50)
  const other = box('p', 300, 50)
  const e = edge('o', 'p', ['next'], [{ x: 220, y: 65 }, { x: 250, y: 65 }, { x: 270, y: 65 }, { x: 300, y: 65 }])
  const pill = pillRows(lay([owner, other]), [{ id: 'o', ports: ['next'] }]).pills[0] as Pill
  const ps = reanchor(e, owner, pill)
  assert.ok(ps[1].x > owner.x + owner.width)
  for (const p of bezier(ps)) assert.ok(!inside(p, owner), `${p.x},${p.y} in owner`)
})
