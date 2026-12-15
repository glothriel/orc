// The Graph tab: the workflow laid out top-down, colored by what
// happened (legend), with the node runs of a clicked node beside it.
import { useEffect, useMemo, useState } from 'react'
import type { Workflow, WorkflowRunDetail } from '../api'
import { type Layout, type Point, layout, layoutKey } from './layout'
import { NodeView } from './NodeView'
import { nodeRunInfo } from './nodeRuns'
import { SelectedNode } from './SelectedNode'
import { owners, pillRows, reanchor } from './selectedGeometry'
import { type NodeSize, nodeSizes } from './sizes'

// path draws an ELK spline: cubic Béziers from the start point, lines for
// any rest.
function path(ps: Point[]): string {
  if (ps.length === 0) return ''
  let d = `M${ps[0].x},${ps[0].y}`
  let i = 1
  for (; i + 2 < ps.length; i += 3) d += ` C${ps[i].x},${ps[i].y} ${ps[i + 1].x},${ps[i + 1].y} ${ps[i + 2].x},${ps[i + 2].y}`
  for (; i < ps.length; i++) d += ` L${ps[i].x},${ps[i].y}`
  return d
}

function Legend() {
  return (
    <details className="legend-box">
      <summary>
        <span className="lg-sum">
          {['blocked', 'waiting', 'working', 'failnow', 'ok', 'none'].map((c) => (
            <i key={c} className={'lg ' + c} />
          ))}
        </span>
        Legend: colours show what happened to each node; ×N = node runs
      </summary>
    <div className="legend">
      <span>
        <i className="lg blocked" />
        blocked now
      </span>
      <span>
        <i className="lg waiting" />
        waiting now
      </span>
      <span>
        <i className="lg working" />
        running now
      </span>
      <span>
        <i className="lg failnow" />
        failed — the cause of the block
      </span>
      <span>
        <i className="lg ok" />
        ran, last node run ok (red dot = earlier failed node runs, recovered)
      </span>
      <span>
        <i className="lg none" />
        never run
      </span>
      <span>×N = node runs · green solid = taken, grey dashed = not taken</span>
    </div>
    </details>
  )
}

// Laid is the last finished layout with what it was laid out for.
type Laid = { key: string; workflow: Workflow; sizes: Map<string, NodeSize>; layout: Layout }

function GraphSVG({ detail, laid, selected, onSelect }: { detail: WorkflowRunDetail; laid: Laid; selected: string | null; onSelect: (id: string) => void }) {
  const lay = laid.layout
  const def = laid.workflow
  const info = useMemo(() => nodeRunInfo(detail), [detail])
  const taken = (e: Layout['edges'][number]) => e.ports.some((p) => info.taken.has(`${e.from}:${p}`))
  // taken edges are drawn last, over the others
  const edges = [...lay.edges].sort((a, b) => Number(taken(a)) - Number(taken(b)))
  // the selected node is an overlay: pills below it and below the senders of
  // its edges, the touching edges start at the pills
  const selBox = lay.nodes.find((b) => b.id === selected)
  const selNode = def.nodes.find((x) => x.id === selected)
  const { pills, extents } = useMemo(() => pillRows(lay, selNode ? owners(selNode, def.edges) : []), [lay, selNode, def.edges])
  const selOut = lay.collapsed.filter((e) => e.from === selected)
  const touches = (e: Layout['edges'][number]) => !!selected && (e.from === selected || e.to === selected)
  // one path per port of a touching edge, from the pill of that port
  const ports = edges.filter(touches).flatMap((e) => {
    const owner = lay.nodes.find((b) => b.id === e.from)
    return e.ports.flatMap((port) => {
      const pill = pills.find((p) => p.key === `${e.from}:${port}`)
      return owner && pill ? [{ key: `${e.id}:${port}`, t: info.taken.has(`${e.from}:${port}`), d: path(reanchor(e, owner, pill)) }] : []
    })
  })
  // left-out edges: taken ones, and those of the selected node (from the pill
  // of the port) and of the node the run is at
  const left = lay.collapsed.flatMap((e) => {
    const t = info.taken.has(`${e.from}:${e.port}`)
    if (!t && e.from !== selected && !info.nodes.get(e.from)?.current) return []
    const a = lay.nodes.find((b) => b.id === e.from)
    const z = lay.nodes.find((b) => b.id === e.to)
    if (!a || !z) return []
    const pill = e.from === selected ? pills.find((p) => p.key === `${e.from}:${e.port}`) : undefined
    const x1 = pill ? pill.x + pill.w / 2 : a.x + a.width / 2
    const y1 = pill ? pill.y + pill.h : a.y + a.height
    const x2 = z.x + z.width / 2
    const y2 = z.y
    const m = (y1 + y2) / 2
    return [{ key: `c:${e.from}:${e.port}`, t, hl: !!pill, d: `M${x1},${y1} C${x1},${m} ${x2},${m} ${x2},${y2}`, title: `${e.from} —${e.port}→ ${e.to}` }]
  })
  left.sort((a, b) => Number(a.t) - Number(b.t))
  ports.sort((a, b) => Number(a.t) - Number(b.t))
  return (
    <svg width={lay.width + extents.left + extents.right} height={lay.height + extents.bottom} className="graph-svg">
      <g transform={`translate(${extents.left},0)`}>
        <defs>
          {['ar0', 'ar1'].map((id) => (
            <marker key={id} id={id} viewBox="0 0 10 10" refX="9" refY="5" markerWidth="7" markerHeight="7" orient="auto-start-reverse">
              <path d="M0,0 L10,5 L0,10 z" className={id} />
            </marker>
          ))}
        </defs>
        {edges
          .filter((e) => !touches(e))
          .map((e) => {
            const t = taken(e)
            return (
              <path key={e.id} d={path(e.points)} className={'ge ' + (t ? 'taken' : 'untaken')} markerEnd={`url(#${t ? 'ar1' : 'ar0'})`}>
                <title>{`${e.from} —${e.ports.join(', ')}→ ${e.to}`}</title>
              </path>
            )
          })}
        {lay.nodes.map((b) => {
          const n = info.nodes.get(b.id)
          const node = def.nodes.find((x) => x.id === b.id)
          const size = laid.sizes.get(b.id)
          if (!n || !node || !size) return null
          const out = lay.collapsed.filter((e) => e.from === b.id)
          return <NodeView key={b.id} collapsed={out} leftOutTaken={out.some((e) => info.taken.has(`${e.from}:${e.port}`))} box={b} size={size} node={node} info={n} map={detail.maps.find((m) => m.node === b.id)} selected={selected === b.id} onSelect={onSelect} />
        })}
        {left.map((p) => (
          <path key={p.key} d={p.d} className={'ge ' + (p.hl ? 'hl ' : '') + (p.t ? 'taken' : 'untaken')} markerEnd={`url(#${p.t ? 'ar1' : 'ar0'})`}>
            <title>{p.title}</title>
          </path>
        ))}
        {ports.map((p) => (
          <path key={p.key} d={p.d} className={'ge hl ' + (p.t ? 'taken' : 'untaken')} markerEnd={`url(#${p.t ? 'ar1' : 'ar0'})`} />
        ))}
        {selBox && selNode && info.nodes.get(selNode.id) && (
          <SelectedNode box={selBox} node={selNode} info={info.nodes.get(selNode.id)!} pills={pills} taken={info.taken} collapsed={selOut} leftOutTaken={selOut.some((e) => info.taken.has(`${e.from}:${e.port}`))} />
        )}
      </g>
    </svg>
  )
}

export function GraphView({ detail, selected, onSelect }: { detail: WorkflowRunDetail; selected: string | null; onSelect: (node: string) => void }) {
  const [laid, setLaid] = useState<Laid | null>(null)
  const [failed, setFailed] = useState(false)
  // laid out once per graph shape and sizes, not on every status change or
  // selection; the previous graph stays until the new layout arrives
  const sizes = nodeSizes(detail)
  const key = layoutKey(detail.workflow, sizes)
  useEffect(() => {
    let cancelled = false
    layout(detail.workflow, sizes).then((l) => {
      if (!cancelled) {
        setFailed(false)
        setLaid({ key, workflow: detail.workflow, sizes, layout: l })
      }
    }).catch(() => !cancelled && setFailed(true))
    return () => {
      cancelled = true
    }
    // the workflow object changes on every update; key captures its shape
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key])
  return (
    <>
      <div className="graphwrap">
        <div className="graph-canvas">
          {failed ? <p className="muted">Layout failed.</p> : laid ? <GraphSVG detail={detail} laid={laid} selected={selected} onSelect={onSelect} /> : <p className="muted">Laying out…</p>}
        </div>
      </div>
      <Legend />
    </>
  )
}
