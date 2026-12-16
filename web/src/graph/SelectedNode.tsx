// The overlay of the selected node, drawn after all edges and nodes: the node
// at full opacity, and the legs and pills of the ports of the node and of the
// senders that lead to it. A map keeps its container.
import type { DefEdge, DefNode } from '../api'
import type { NodeBox } from './layout'
import { AsyncBadge, LeftOutBadge, NodeLabels } from './NodeView'
import type { NodeInfo } from './nodeRuns'
import type { Pill } from './selectedGeometry'

export type SelectedNodeProps = { box: NodeBox; node: DefNode; info: NodeInfo; pills: Pill[]; taken: Set<string>; collapsed?: DefEdge[]; leftOutTaken?: boolean }

export function SelectedNode({ box, node, info, pills, taken, collapsed = [], leftOutTaken = false }: SelectedNodeProps) {
  return (
    <g className={'gn selected ' + info.state}>
      {node.type !== 'map' && (
        <>
          <rect className="sel" x={box.x - 4} y={box.y - 4} width={box.width + 8} height={box.height + 8} rx={8} />
          <rect className="box" x={box.x} y={box.y} width={box.width} height={box.height} rx={6} />
          <NodeLabels box={box} info={info} />
          <AsyncBadge box={box} info={info} leftOut={collapsed.length > 0} />
          <LeftOutBadge box={box} collapsed={collapsed} taken={leftOutTaken} />
        </>
      )}
      {pills.map((p) => {
        const t = taken.has(p.key)
        const cx = p.x + p.w / 2
        return (
          <g key={p.key} className={'port-lbl' + (t ? ' taken' : '')}>
            <title>{p.key}</title>
            <path className={'leg' + (t ? ' taken' : '')} d={`M${p.ax},${p.ay} C${p.ax},${p.ay + 6} ${cx},${p.y - 6} ${cx},${p.y}`} />
            <circle className={'leg-dot' + (t ? ' taken' : '')} cx={p.ax} cy={p.ay} r={3} />
            <rect x={p.x} y={p.y} width={p.w} height={p.h} rx={p.h / 2} />
            <text x={cx} y={p.y + p.h / 2 + 4} textAnchor="middle">
              {p.port}
            </text>
          </g>
        )
      })}
    </g>
  )
}
