// The one line saying why a workflow run is in its attention state, as in the
// list, the map items and the banner.
import type { Attention } from './api'
import { LinkIcon } from './components'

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

// WaitsOn is the plain-words wait of a waiting or blocked workflow run, with its link.
export function WaitsOn({ a }: { a: Attention }) {
  if (!a.waiting_on) return <>waiting for an event</>
  return (
    <>
      waiting for {a.waiting_on.text}
      {a.waiting_on.link && <LinkIcon link={a.waiting_on.link} stopPropagation />}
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
          <WaitsOn a={a} />
        </>
      )
    case 'blocked':
      return (
        <>
          <Via a={a} />
          <b>{a.reason || 'blocked'}</b>
          {a.waiting_on ? (
            <>
              ; <WaitsOn a={a} />
            </>
          ) : null}
        </>
      )
  }
}
