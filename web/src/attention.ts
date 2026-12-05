// Client-side helpers for the derived attention of a workflow run.
import type { Attention, AttentionState, Failure, WorkflowRun, WorkflowRunDetail, MapItem, NodeRun } from './api'

export type AttentionFilter = 'open' | 'all' | 'needs' | 'blocked' | 'waiting' | 'working' | 'done' | 'failed'

export const attentionFilters: { value: AttentionFilter; label: string }[] = [
  { value: 'open', label: 'not done' },
  { value: 'all', label: 'all' },
  { value: 'needs', label: 'needs you' },
  { value: 'blocked', label: 'blocked' },
  { value: 'waiting', label: 'waiting' },
  { value: 'working', label: 'working' },
  { value: 'done', label: 'done' },
  { value: 'failed', label: 'failed' },
]

// attentionOf is the workflow run's attention, or one made from its status when
// the CP sent none (a workflow run without state yet).
export function attentionOf(i: WorkflowRun): Attention {
  if (i.attention) return i.attention
  const state: AttentionState = i.status === 'running' ? 'working' : i.status === 'failed' ? 'failed' : 'done'
  return { state, reason: i.status === 'failed' ? i.error : undefined, since: i.updated_at }
}

export function matchesFilter(i: WorkflowRun, f: AttentionFilter): boolean {
  const s = attentionOf(i).state
  switch (f) {
    case 'all':
      return true
    case 'open':
      return s !== 'done'
    case 'needs':
      return s === 'blocked' || s === 'waiting'
    default:
      return s === f
  }
}

// itemState is the badge of a map item: its child's attention while it
// runs, else its own status (a failed item's attention only says why).
export function itemState(it: MapItem): string {
  return (it.status === 'running' && it.attention?.state) || it.status
}

// nodeAt is the attention's node, with its node run when it is a failed one.
export function nodeAt(a: Attention): string {
  return a.number ? `${a.node}#${a.number}` : (a.node ?? '')
}

// currentRun is the node run a workflow run is at: the latest running one,
// else the last node run of the state's node. undefined when it ended.
export function currentRun(d: WorkflowRunDetail): NodeRun | undefined {
  if (d.workflow_run.status !== 'running') return undefined
  let cur: NodeRun | undefined
  for (const r of d.node_runs) {
    if (r.status === 'running' && (!cur || r.started_at >= cur.started_at)) cur = r
  }
  if (cur) return cur
  for (const r of d.node_runs) {
    if (r.node === d.state?.node && (!cur || r.number >= cur.number)) cur = r
  }
  return cur
}

// isFailed: the run left through a failure (or ended the workflow run failed).
export function isFailed(r: NodeRun): boolean {
  return r.status === 'failed' || !!r.error
}

// recoveredIn is the node run of the same node that succeeded after a failed
// run, if any.
export function recoveredIn(runs: NodeRun[], r: NodeRun): number | undefined {
  let v: number | undefined
  for (const x of runs) {
    if (x.node === r.node && x.number > r.number && x.status === 'done' && !x.error && (v === undefined || x.number < v)) v = x.number
  }
  return v
}

// ownFailure is the failure that blocks the workflow run itself (not bubbled
// from a child).
export function ownFailure(d: WorkflowRunDetail, a: Attention): Failure | undefined {
  return a.state === 'blocked' && !a.path?.length ? (d.state?.failure ?? undefined) : undefined
}

// blockedWhy says why a blocked workflow run is blocked: the exhausted budget
// at its node, the failure's error, else the CP's reason.
export function blockedWhy(f: Failure | undefined, a: Attention): string {
  if (f?.budget) return `${f.error || 'budget exhausted: ' + f.budget.name} at ${f.node}`
  return f?.error || a.reason || 'blocked'
}
