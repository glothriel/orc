// One node of the graph, drawn from the box it was laid out with.
import type { DefNode, MapExpansion } from '../api'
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

export function NodeView({ box: b, size, node, info: n, map, selected, onSelect }: NodeViewProps) {
  return (
    <g className={'gn ' + n.state} onClick={() => onSelect(b.id)}>
      <title>{`${b.id} (${node.type})`}</title>
      {selected && <rect className="sel" x={b.x - 4} y={b.y - 4} width={b.width + 8} height={b.height + 8} rx={8} />}
      <rect className={'box' + (n.current && n.state === 'working' ? ' pulse' : '')} x={b.x} y={b.y} width={b.width} height={b.height} rx={6} />
      <NodeLabels box={b} info={n} />
      {node.type === 'map' && <MapNode box={b} size={size} node={node} map={map} />}
    </g>
  )
}
