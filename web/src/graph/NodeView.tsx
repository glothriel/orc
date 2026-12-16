// One node of the graph, drawn from the box it was laid out with.
import type { DefEdge, DefNode, MapExpansion } from '../api'
import type { NodeBox } from './layout'
import { MapNode } from './MapNode'
import { asyncDots, type NodeInfo } from './nodeRuns'
import type { NodeSize } from './sizes'

export type NodeViewProps = {
  box: NodeBox
  size: NodeSize
  node: DefNode
  info: NodeInfo
  map: MapExpansion | undefined
  selected: boolean
  collapsed?: DefEdge[]
  leftOutTaken?: boolean
  onSelect: (id: string) => void
}

// NodeLabels is the id, the node run count and the failed node runs of a node.
export function NodeLabels({ box: b, info: n }: { box: NodeBox; info: NodeInfo }) {
  return (
    <>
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
    </>
  )
}

// AsyncBadge is an icon and one dot per child workflow run of an async node
// (oldest first, at most 8 then +N; one gray dot when it never ran), at the
// top right, left of the left-out badge when there is one.
export function AsyncBadge({ box: b, info: n, leftOut = false }: { box: NodeBox; info: NodeInfo; leftOut?: boolean }) {
  const kids = n.asyncChildren
  if (!kids) return null
  const { shown, more } = asyncDots(kids)
  const w = 22 + shown.length * 9 + (more > 0 ? 18 : 0)
  const x = b.x + b.width - w - 4 - (leftOut ? 30 : 0), y = b.y - 8
  return (
    <g className="async-badge">
      <title>{kids.length === 0 ? 'async node: no child workflow run yet' : `child workflow runs: ${kids.join(', ')}`}</title>
      <rect x={x} y={y} width={w} height={15} rx={7.5} />
      <path className="ico" d={`M${x + 7},${y + 4} v4 h6 M${x + 10.5},${y + 5.5} l2.5,2.5 -2.5,2.5`} />
      {shown.map((st, i) => <circle key={i} className={'dot st-' + st} cx={x + 20 + i * 9} cy={y + 7.5} r={3} />)}
      {more > 0 && <text x={x + 20 + shown.length * 9 - 3} y={y + 10.5}>+{more}</text>}
    </g>
  )
}

// LeftOutBadge sits at the top right of a node with edges left out of the
// layout: an arrow with a warning sign, taken (run took one) or muted.
export function LeftOutBadge({ box: b, collapsed, taken }: { box: NodeBox; collapsed: DefEdge[]; taken: boolean }) {
  if (collapsed.length === 0) return null
  const x = b.x + b.width - 31, y = b.y - 8
  return (
    <g className={'node-badge' + (taken ? ' taken' : '')} transform={`translate(${x + 27} ${y + 7.5}) scale(0.8) translate(${-(x + 27)} ${-(y + 7.5)})`}>
      <title>{`Left out of the layout: ${collapsed.map((e) => `${e.port} → ${e.to}`).join(', ')}${taken ? ' (taken)' : ''}`}</title>
      <rect x={x} y={y} width={27} height={15} rx={7.5} />
      <path className="ico" d={`M${x + 8.5},${y + 3.5} L${x + 13},${y + 11} L${x + 4},${y + 11} Z`} />
      <path className="bang" d={`M${x + 8.5},${y + 6} V${y + 8} M${x + 8.5},${y + 9.4} V${y + 9.5}`} />
      <path className="ico" d={`M${x + 19.5},${y + 3.5} V${y + 11} M${x + 16.5},${y + 8.2} L${x + 19.5},${y + 11.2} L${x + 22.5},${y + 8.2}`} />
    </g>
  )
}

export function NodeView({ box: b, size, node, info: n, map, selected, onSelect, collapsed = [], leftOutTaken = false }: NodeViewProps) {
  return (
    <g className={'gn ' + n.state} onClick={() => onSelect(b.id)}>
      <title>{`${b.id} (${node.type})`}</title>
      {selected && <rect className="sel" x={b.x - 4} y={b.y - 4} width={b.width + 8} height={b.height + 8} rx={8} />}
      <rect className={'box' + (n.current && n.state === 'working' ? ' pulse' : '')} x={b.x} y={b.y} width={b.width} height={b.height} rx={6} />
      <NodeLabels box={b} info={n} />
      <AsyncBadge box={b} info={n} leftOut={collapsed.length > 0} />
      <LeftOutBadge box={b} collapsed={collapsed} taken={leftOutTaken} />
      {node.type === 'map' && <MapNode box={b} size={size} node={node} map={map} />}
    </g>
  )
}
