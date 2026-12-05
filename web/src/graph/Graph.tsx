// The Graph tab: the workflow laid out top-down, colored by what
// happened (legend), with the node runs of a clicked node beside it.
import { useEffect, useMemo, useState } from 'react'
import type { WorkflowRunDetail } from '../api'
import { NodePanel } from '../NodePanel'
import { type Layout, type Point, layout, layoutKey } from './layout'
import { nodeRunInfo } from './nodeRuns'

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
      <span>×N = node runs · solid edge = taken</span>
    </div>
  )
}

function GraphSVG({ detail, lay, selected, onSelect }: { detail: WorkflowRunDetail; lay: Layout; selected: string | null; onSelect: (id: string) => void }) {
  const info = useMemo(() => nodeRunInfo(detail), [detail])
  const taken = (e: Layout['edges'][number]) => e.ports.some((p) => info.taken.has(`${e.from}:${p}`))
  // taken edges are drawn last, over the others
  const edges = [...lay.edges].sort((a, b) => Number(taken(a)) - Number(taken(b)))
  return (
    <svg width={lay.width} height={lay.height} className="graph-svg">
      <defs>
        {['ar0', 'ar1'].map((id) => (
          <marker key={id} id={id} viewBox="0 0 10 10" refX="9" refY="5" markerWidth="7" markerHeight="7" orient="auto-start-reverse">
            <path d="M0,0 L10,5 L0,10 z" className={id} />
          </marker>
        ))}
      </defs>
      {edges.map((e) => {
        const t = taken(e)
        return (
          <path key={e.id} d={path(e.points)} className={'ge ' + (t ? 'taken' : 'untaken')} markerEnd={`url(#${t ? 'ar1' : 'ar0'})`}>
            <title>{`${e.from} —${e.ports.join(', ')}→ ${e.to}`}</title>
          </path>
        )
      })}
      {lay.nodes.map((b) => {
        const n = info.nodes.get(b.id)
        if (!n) return null
        const kind = detail.workflow.nodes.find((x) => x.id === b.id)?.type ?? ''
        return (
          <g key={b.id} className={'gn ' + n.state} onClick={() => onSelect(b.id)}>
            <title>{`${b.id} (${kind})`}</title>
            {selected === b.id && <rect className="sel" x={b.x - 4} y={b.y - 4} width={b.width + 8} height={b.height + 8} rx={8} />}
            <rect className={'box' + (n.current ? ' pulse' : '')} x={b.x} y={b.y} width={b.width} height={b.height} rx={6} />
            <text x={b.x + 8} y={b.y + 19} className="label">
              {b.id}
            </text>
            {n.nodeRuns > 1 && (
              <text x={b.x + b.width - 6} y={b.y + 19} textAnchor="end" className="node-runs">
                ×{n.nodeRuns}
              </text>
            )}
            {n.fails > 0 && (
              <g className="fails">
                <circle cx={b.x + b.width} cy={b.y} r={8} />
                <text x={b.x + b.width} y={b.y + 4} textAnchor="middle">
                  {n.fails}
                </text>
              </g>
            )}
          </g>
        )
      })}
    </svg>
  )
}

export function GraphView({ detail }: { detail: WorkflowRunDetail }) {
  const [selected, setSelected] = useState<string | null>(null)
  const [lay, setLay] = useState<{ key: string; layout: Layout } | null>(null)
  // laid out once per graph shape, not on every status change
  const key = layoutKey(detail.workflow)
  useEffect(() => {
    let cancelled = false
    layout(detail.workflow).then((l) => {
      if (!cancelled) setLay({ key, layout: l })
    })
    return () => {
      cancelled = true
    }
    // the workflow object changes on every update; key captures its shape
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key])
  const node = selected ? detail.workflow.nodes.find((n) => n.id === selected) : undefined
  return (
    <>
      <Legend />
      <div className="graphwrap">
        <div className="graph-canvas">
          {lay?.key === key ? (
            <GraphSVG detail={detail} lay={lay.layout} selected={selected} onSelect={setSelected} />
          ) : (
            <p className="muted">Laying out…</p>
          )}
        </div>
        <aside className="side">
          {node ? (
            <NodePanel key={node.id} detail={detail} node={node} onClose={() => setSelected(null)} />
          ) : (
            <span className="muted">click a node to see its node runs</span>
          )}
        </aside>
      </div>
    </>
  )
}
