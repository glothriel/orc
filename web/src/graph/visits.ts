// What happened in an instance, derived for the graph: visited nodes, taken
// edges, failure counts and the node that blocks now.
import type { InstanceDetail } from '../api'
import { attentionOf } from '../attention'

export type VisitInfo = {
  visited: Set<string>
  // "from:port" of every edge a visit left through
  taken: Set<string>
  // failed visits per node, not counting the one blocking now
  recovered: Map<string, number>
  // the node of state.failure while it blocks
  failed?: string
  // attention state of the current node, when the instance is running
  attention?: string
}

export function visitInfo(d: InstanceDetail): VisitInfo {
  const visited = new Set<string>()
  const taken = new Set<string>()
  const recovered = new Map<string, number>()
  const f = d.state?.failure ?? undefined
  for (const r of d.node_runs) {
    visited.add(r.node)
    if (r.port) taken.add(`${r.node}:${r.port}`)
    if (r.status === 'failed' && !(f && f.node === r.node && f.visit === r.visit)) {
      recovered.set(r.node, (recovered.get(r.node) ?? 0) + 1)
    }
  }
  if (d.state?.node) visited.add(d.state.node)
  const running = d.instance.status === 'running'
  return {
    visited,
    taken,
    recovered,
    failed: running ? f?.node : undefined,
    attention: running ? attentionOf(d.instance).state : undefined,
  }
}
