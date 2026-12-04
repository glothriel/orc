// Client-side helpers for the derived attention of an instance.
import type { Attention, AttentionState, Failure, Instance, InstanceDetail, MapItem, NodeRun } from './api'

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

// attentionOf is the instance's attention, or one made from its status when
// the CP sent none (an instance without state yet).
export function attentionOf(i: Instance): Attention {
  if (i.attention) return i.attention
  const state: AttentionState = i.status === 'running' ? 'working' : i.status === 'failed' ? 'failed' : 'done'
  return { state, reason: i.status === 'failed' ? i.error : undefined, since: i.updated_at }
}

export function matchesFilter(i: Instance, f: AttentionFilter): boolean {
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

// nodeAt is the attention's node, with its visit when it is a failed one.
export function nodeAt(a: Attention): string {
  return a.visit ? `${a.node}#${a.visit}` : (a.node ?? '')
}

// currentRun is the node run an instance is at: the latest running one,
// else the last visit of the state's node. undefined when it ended.
export function currentRun(d: InstanceDetail): NodeRun | undefined {
  if (d.instance.status !== 'running') return undefined
  let cur: NodeRun | undefined
  for (const r of d.node_runs) {
    if (r.status === 'running' && (!cur || r.started_at >= cur.started_at)) cur = r
  }
  if (cur) return cur
  for (const r of d.node_runs) {
    if (r.node === d.state?.node && (!cur || r.visit >= cur.visit)) cur = r
  }
  return cur
}

// isFailed: the run left through a failure (or ended the instance failed).
export function isFailed(r: NodeRun): boolean {
  return r.status === 'failed' || !!r.error
}

// recoveredIn is the visit of the same node that succeeded after a failed
// run, if any.
export function recoveredIn(runs: NodeRun[], r: NodeRun): number | undefined {
  let v: number | undefined
  for (const x of runs) {
    if (x.node === r.node && x.visit > r.visit && x.status === 'done' && !x.error && (v === undefined || x.visit < v)) v = x.visit
  }
  return v
}

// ownFailure is the failure that blocks the instance itself (not bubbled
// from a child).
export function ownFailure(d: InstanceDetail, a: Attention): Failure | undefined {
  return a.state === 'blocked' && !a.path?.length ? (d.state?.failure ?? undefined) : undefined
}

// blockedWhy says why a blocked instance is blocked: the exhausted budget
// at its node, the failure's error, else the CP's reason.
export function blockedWhy(f: Failure | undefined, a: Attention): string {
  if (f?.budget) return `${f.error || 'budget exhausted: ' + f.budget.name} at ${f.node}`
  return f?.error || a.reason || 'blocked'
}
