// What happened in a workflow run, for the graph: the state of every node
// and the edges taken.
import type { WorkflowRunDetail, NodeRun } from '../api'
import { attentionOf, currentRun, isFailed } from '../attention'

// NodeState: the attention state of the current node, failnow for the
// failure that blocks (or failed the workflow run), ok when run, none when
// never run.
export type NodeState = 'working' | 'waiting' | 'blocked' | 'failnow' | 'ok' | 'none'

export type NodeInfo = { state: NodeState; nodeRuns: number; fails: number; current: boolean }

export type NodeRunInfo = {
  nodes: Map<string, NodeInfo>
  // "from:port" of every port a finished node run left through
  taken: Set<string>
}

export function nodeRunInfo(d: WorkflowRunDetail): NodeRunInfo {
  const runs = new Map<string, NodeRun[]>()
  const taken = new Set<string>()
  for (const r of [...d.node_runs].sort((a, b) => a.number - b.number)) {
    runs.set(r.node, [...(runs.get(r.node) ?? []), r])
    if (r.port) taken.add(`${r.node}:${r.port}`)
  }
  const running = d.workflow_run.status === 'running'
  const cur = currentRun(d)
  const f = running ? d.state?.failure : undefined
  const a = attentionOf(d.workflow_run)
  const nodes = new Map<string, NodeInfo>()
  for (const n of d.workflow.nodes) {
    const vs = runs.get(n.id) ?? []
    const last = vs[vs.length - 1]
    const info: NodeInfo = { state: 'none', nodeRuns: vs.length, fails: 0, current: false }
    if (cur && cur.node === n.id && a.state !== 'done' && a.state !== 'failed') {
      info.state = a.state
      info.current = true
    } else if (last && ((f && f.node === n.id && f.number === last.number) || (d.workflow_run.status === 'failed' && isFailed(last)))) {
      info.state = 'failnow'
    } else if (last) {
      info.state = 'ok'
      info.fails = vs.filter(isFailed).length
    }
    nodes.set(n.id, info)
  }
  return { nodes, taken }
}
