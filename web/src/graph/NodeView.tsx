// One node of the graph, drawn from the box it was laid out with.
import type { DefEdge, DefNode, MapExpansion } from '../api'
import type { NodeBox } from './layout'
import { MapNode } from './MapNode'
import type { NodeInfo } from './nodeRuns'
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

// LeftOutBadge sits at the top right of a node with edges left out of the
// layout: an arrow with a warning sign, taken (run took one) or muted.
export function LeftOutBadge({ box: b, collapsed, taken }: { box: NodeBox; collapsed: DefEdge[]; taken: boolean }) {
  if (collapsed.length === 0) return null
  const x = b.x + b.width - 34, y = b.y - 9
  return (
    <g className={'node-badge' + (taken ? ' taken' : '')}>
      <title>{`Left out of the layout: ${collapsed.map((e) => `${e.port} → ${e.to}`).join(', ')}${taken ? ' (taken)' : ''}`}</title>
      <rect x={x} y={y} width={26} height={17} rx={8.5} />
      <path className="ico" d={`M${x + 8},${y + 3.5} L${x + 13},${y + 12} L${x + 3},${y + 12} Z`} />
      <path className="bang" d={`M${x + 8},${y + 6.5} V${y + 9} M${x + 8},${y + 10.6} V${y + 10.8}`} />
      <path className="ico" d={`M${x + 19},${y + 3} V${y + 12} M${x + 16},${y + 9} L${x + 19},${y + 12.5} L${x + 22},${y + 9}`} />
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
      <LeftOutBadge box={b} collapsed={collapsed} taken={leftOutTaken} />
      {node.type === 'map' && <MapNode box={b} size={size} node={node} map={map} />}
    </g>
  )
}
