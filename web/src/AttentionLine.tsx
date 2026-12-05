// The one line saying why a workflow run is in its attention state, as in the
// list, the map items and the banner.
import type { Attention } from './api'
import { Filters } from './components'

// Via lists the bubbled path: each map item down to the origin child.
function Via({ a }: { a: Attention }) {
  return (
    <>
      {a.path?.map((p) => (
        <span key={p.workflow_run}>
          <b>{p.key}</b> <span className="muted">({p.node})</span> —{' '}
        </span>
      ))}
    </>
  )
}

export function OneLine({ a }: { a: Attention }) {
  switch (a.state) {
    case 'done':
      return <span className="muted">finished</span>
    case 'failed':
      return (
        <>
          <Via a={a} />
          {a.reason || 'failed'}
        </>
      )
    case 'working':
      return (
        <>
          <Via a={a} />
          {a.node ? <code>{a.node}</code> : 'a node'} running
        </>
      )
    case 'waiting':
      return (
        <>
          <Via a={a} />
          {a.waiting_for?.length ? (
            <>
              waiting for <Filters list={a.waiting_for} />
            </>
          ) : (
            <>
              waiting at <code>{a.node}</code>
            </>
          )}
        </>
      )
    case 'blocked':
      return (
        <>
          <Via a={a} />
          <b>{a.reason || 'blocked'}</b>
          {a.waiting_for?.length ? (
            <>
              ; waiting for <Filters list={a.waiting_for} />
            </>
          ) : null}
        </>
      )
  }
}
