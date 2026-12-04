// The banner of an instance page: what blocks, since when and what a human
// must do, by attention state (R7).
import type { Attention, InstanceDetail, PathStep } from '../api'
import { formatTime } from '../api'
import { summaryLine } from '../attention'
import { Link } from '../components'
import { instancePath } from '../router'

// PathLinks lists the bubbled path from the parent down to the origin child.
function PathLinks({ path }: { path: PathStep[] }) {
  return (
    <span className="path">
      {path.map((p, i) => (
        <span key={i}>
          {i > 0 && ' → '}
          <Link to={instancePath(p.instance)}>{p.instance}</Link>
          {` (${p.node}[${p.key}])`}
        </span>
      ))}
    </span>
  )
}

export function Banner({ detail }: { detail: InstanceDetail }) {
  const inst = detail.instance
  const a: Attention | undefined = inst.attention
  if (inst.status !== 'running' || !a || (a.state !== 'blocked' && a.state !== 'waiting')) {
    return inst.error ? <p className="error banner">{inst.error}</p> : null
  }
  const failure = detail.state?.failure
  const bubbled = !!a.path && a.path.length > 0
  const origin = bubbled ? a.path![a.path!.length - 1] : undefined
  const act = inst.links?.[0]
  return (
    <section className={'attention-banner attention-' + a.state}>
      <div>
        <strong>{a.state === 'blocked' ? 'Blocked' : 'Waiting'}</strong>
        {bubbled && origin ? ` in child ${origin.instance}` : ''}: {summaryLine(a)}
        {a.since && <span className="muted"> · since {formatTime(a.since)}</span>}
      </div>
      {bubbled && (
        <div>
          Path: <PathLinks path={a.path!} />
        </div>
      )}
      {!bubbled && failure && (
        <div>
          Last error: {failure.node}#{failure.visit}
          {failure.error ? ` — ${failure.error}` : ''}
          {failure.budget ? ` (budget ${failure.budget.name} of ${failure.budget.max} exhausted)` : ''}
        </div>
      )}
      {a.waiting_for && a.waiting_for.length > 0 && (
        <div>Unblocks when: {a.waiting_for.join(', ')}</div>
      )}
      {act && (
        <div>
          Act on:{' '}
          <a href={act.url} target="_blank" rel="noreferrer">
            {act.label || act.url}
          </a>
        </div>
      )}
    </section>
  )
}
