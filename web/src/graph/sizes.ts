// Node sizes of the graph: the input of a layout besides the workflow.
// Imports no elkjs, so it can be tested and used outside the layout chunk.
import type { WorkflowRunDetail } from '../api.ts'
import { mapSize } from './sizeMap.ts'

export const NODE_H = 30

// NodeSize is the box a node is laid out with. mode is set by map nodes:
// cells for one cell per item, counts for a count per state.
export type NodeSize = { width: number; height: number; mode?: 'cells' | 'counts' }

// nodeWidth fits the id and the ×N node run count at 12px.
export function nodeWidth(id: string): number {
  return Math.max(120, Math.round(id.length * 7.4) + 44)
}

// nodeSizes gives every node of the workflow its box. Selection is not an
// input, and neither is a node run state.
export function nodeSizes(detail: WorkflowRunDetail): Map<string, NodeSize> {
  const sizes = new Map<string, NodeSize>()
  for (const n of detail.workflow.nodes) {
    const base: NodeSize = { width: nodeWidth(n.id), height: NODE_H }
    sizes.set(n.id, mapSize(n, detail.maps.find((m) => m.node === n.id), base))
  }
  return sizes
}
