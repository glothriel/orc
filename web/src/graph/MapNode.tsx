// The body of a map node: a container of its items, one cell per item
// coloured by item state, or counts per state above MAP_CELLS_MAX items.
import type { MouseEvent } from 'react'
import type { DefNode, MapExpansion } from '../api'
import { itemState } from '../attention'
import { navigate, workflowRunPath } from '../router'
import type { NodeBox } from './layout'
import { CELL, CELLS_PER_ROW, HEADER_H, mapRun } from './sizeMap'
import type { NodeSize } from './sizes'

export type MapNodeProps = { box: NodeBox; size: NodeSize; node: DefNode; map: MapExpansion | undefined }

// open follows a plain click in the app; other clicks (middle, modified)
// are left to the browser, as for any anchor.
function open(to: string) {
  return (e: MouseEvent) => {
    e.stopPropagation()
    if (e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return
    e.preventDefault()
    navigate(to)
  }
}

export function MapNode({ box: b, size, node, map }: MapNodeProps) {
  const items = map?.items ?? []
  const run = mapRun(node, map)
  const counts = new Map<string, number>()
  for (const it of items) counts.set(itemState(it), (counts.get(itemState(it)) ?? 0) + 1)
  return (
    <g className="map-body">
      <line x1={b.x} x2={b.x + b.width} y1={b.y + HEADER_H - 4} y2={b.y + HEADER_H - 4} className="map-sep" />
      {items.length === 0 && (
        <text x={b.x + 8} y={b.y + HEADER_H + 14} className="map-counts">
          no items{run ? ` — runs ${run}` : ''}
        </text>
      )}
      {items.length > 0 && size.mode === 'counts' && (
        <foreignObject x={b.x + 6} y={b.y + HEADER_H} width={b.width - 12} height={b.height - HEADER_H}>
          <div className="map-counts">
            {[...counts].map(([s, c]) => (
              <span key={s} className={'map-count st-' + s}>
                <i />
                {c} {s}
              </span>
            ))}
          </div>
        </foreignObject>
      )}
      {items.length > 0 &&
        size.mode === 'cells' &&
        items.map((it, i) => {
          const st = itemState(it)
          const x = b.x + 12 + (i % CELLS_PER_ROW) * CELL
          const y = b.y + HEADER_H + Math.floor(i / CELLS_PER_ROW) * CELL
          const cell = (
            <g className={'map-cell st-' + st + (it.child_id ? ' link' : '')}>
              <title>{`${it.key}: ${st}`}</title>
              <rect x={x} y={y} width={CELL - 3} height={CELL - 3} rx={3} />
            </g>
          )
          if (!it.child_id) return <g key={it.key}>{cell}</g>
          const to = workflowRunPath(it.child_id)
          return (
            <a key={it.key} href={to} onClick={open(to)}>
              {cell}
            </a>
          )
        })}
    </g>
  )
}
