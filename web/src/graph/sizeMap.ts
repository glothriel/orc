// The size of a map node. The only place that changes sizes of nodes by kind.
import type { DefNode, MapExpansion } from '../api.ts'
import type { NodeSize } from './sizes.ts'

export const MAP_CELLS_MAX = 50
export const CELLS_PER_ROW = 8
export const CELL = 16
export const HEADER_H = 30

// mapRun is the workflow a map node runs for its items.
export function mapRun(node: DefNode, m: MapExpansion | undefined): string {
  return m?.run || (typeof node.attrs?.run === 'string' ? node.attrs.run : '')
}

// mapSize returns the box of a node; a node that is not a map keeps base.
// It depends on the item count only, never on item states.
export function mapSize(node: DefNode, map: MapExpansion | undefined, base: NodeSize): NodeSize {
  if (node.type !== 'map') return base
  const count = map?.items.length ?? 0
  const width = Math.max(base.width, CELLS_PER_ROW * CELL + 24, 190)
  if (count === 0) return { width, height: HEADER_H + 22, mode: 'counts' }
  if (count > MAP_CELLS_MAX) return { width: Math.max(width, 300), height: HEADER_H + 24, mode: 'counts' }
  return { width, height: HEADER_H + Math.ceil(count / CELLS_PER_ROW) * CELL + 12, mode: 'cells' }
}
