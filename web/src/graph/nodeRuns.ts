// What happened in a workflow run, for the graph: the state of every node
// and the edges taken.
import type { WorkflowRunDetail, NodeRun } from '../api'
import { asyncState, queuedAsyncRuns, attentionOf, currentRun, isFailed } from '../attention.ts'

// NodeState: the attention state of the current node, failnow for the
// failure that blocks (or failed the workflow run), ok when run, none when
// never run.
export type NodeState = 'working' | 'waiting' | 'blocked' | 'failnow' | 'ok' | 'none'

export type NodeInfo = { state: NodeState; nodeRuns: number; fails: number; current: boolean; asyncChildren?: string[] }

// ASYNC_MAX is how many dots an async badge draws before it says +N.
export const ASYNC_MAX = 8

// asyncDots: the states drawn as dots (one gray dot when the node never ran,
// at most ASYNC_MAX) and the number left out.
export function asyncDots(states: string[]): { shown: string[]; more: number } {
  const shown = states.length === 0 ? ['none'] : states.slice(0, ASYNC_MAX)
  return { shown, more: Math.max(0, states.length - shown.length) }
}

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
    if (n.type === 'async') {
      const dots = (d.asyncs ?? []).map((c) => ({ at: c.node_run, st: c.node === n.id ? asyncState(c) : '' })).filter((x) => x.st)
      for (const r of queuedAsyncRuns(d, n)) dots.push({ at: r.number, st: 'queued' })
      info.asyncChildren = dots.sort((a, b) => a.at - b.at).map((x) => x.st)
    }
    nodes.set(n.id, info)
  }
  return { nodes, taken }
}
