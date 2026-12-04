// Client-side helpers for the derived attention of an instance.
import type { Attention, AttentionState, Instance } from './api'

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

// waitingFor writes the stored filters for a summary line.
function waitingFor(a: Attention): string {
  return (a.waiting_for ?? []).join(', ')
}

// summaryLine is one line saying why the instance is in its state.
export function summaryLine(a: Attention): string {
  const via = a.path && a.path.length > 0 ? 'via ' + a.path.map((p) => `${p.node}[${p.key}]`).join(' → ') + ': ' : ''
  switch (a.state) {
    case 'blocked':
      return via + (a.reason || 'blocked') + (a.waiting_for?.length ? ` — resume on ${waitingFor(a)}` : '')
    case 'waiting':
      return via + (a.waiting_for?.length ? `waiting for ${waitingFor(a)}` : `waiting at ${a.node ?? 'a wait'}`)
    case 'working':
      return via + (a.node ? `running ${a.node}` : 'running')
    case 'failed':
      return a.reason || 'failed'
    default:
      return ''
  }
}
