// The Timeline tab: the Now card of the current node (a map: its items)
// and the finished node runs, newest first.
import type { Attention, WorkflowRunDetail, MapExpansion, MapItem, NodeRun } from '../api'
import { attentionOf, blockedWhy, currentRun, isFailed, itemState, ownFailure, recoveredIn } from '../attention'
import { OneLine } from '../AttentionLine'
import { Filters, Link, LinkIcon, Since, Status, Time } from '../components'
import { workflowRunPath } from '../router'
import type { Selection } from '../selection'
import { took } from '../time'

function Kind({ kind }: { kind?: string }) {
  return kind ? <span className="kind">{kind}</span> : null
}

function ItemsTable({ map }: { map: MapExpansion }) {
  return (
    <table>
      <thead>
        <tr>
          <th>Item</th>
          <th>Attention</th>
          <th className="grow"></th>
          <th>Since</th>
        </tr>
      </thead>
      <tbody>
        {map.items.map((it) => (
          <tr key={it.key}>
            <td>
              {it.child_id ? (
                <Link to={workflowRunPath(it.child_id)} title={it.child_id}>
                  <b>{it.key}</b>
                </Link>
              ) : (
                <b>{it.key}</b>
              )}
              {it.attempt && it.attempt > 1 ? <span className="muted"> attempt {it.attempt}</span> : null}
            </td>
            <td>
              <Status status={itemState(it)} />
            </td>
            <td>
              {it.attention ? (
                <OneLine a={it.attention} />
              ) : !it.child_id ? (
                <span className="muted">not started{it.needs.length ? ` (needs ${it.needs.join(', ')})` : ''}</span>
              ) : (
                <span className="muted">{it.status === 'done' ? 'finished' : it.status}</span>
              )}
            </td>
            <td>
              <Since at={it.attention?.since} />
            </td>
          </tr>
        ))}
      </tbody>
    </table>
  )
}

// NowCard is the current node: a map's items, else what it does or waits for.
function NowCard({ detail, run, a, picked, onSelect }: { detail: WorkflowRunDetail; run: NodeRun; a: Attention; picked: boolean; onSelect: () => void }) {
  const kind = detail.workflow.nodes.find((n) => n.id === run.node)?.type
  const map = kind === 'map' ? detail.maps.find((m) => m.node === run.node) : undefined
  const own = !a.path?.length
  // a map shows the worst of its items; any other node its own state
  const state = map || own ? a.state : 'working'
  const since = map || own ? a.since : run.started_at
  return (
    <div className={'card selectable ' + state + (picked ? ' picked' : '')} onClick={onSelect}>
      <div className="t">
        <code>
          {run.node}#{run.number}
        </code>
        <Kind kind={kind} />
        <Status status={state} />
        <span className="muted normal">
          since <Since at={since} />
        </span>
      </div>
      {map ? (
        <ItemsTable map={map} />
      ) : state === 'blocked' ? (
        <>
          <div>
            <b>{blockedWhy(ownFailure(detail, a), a)}</b>
          </div>
          <div>
            unblocks when <Filters list={a.waiting_for} />
          </div>
        </>
      ) : state === 'waiting' ? (
        <div>
          waiting for <Filters list={a.waiting_for} />
        </div>
      ) : run.edge ? (
        <div>
          on edge <b>{run.edge}</b>
        </div>
      ) : run.waiting ? (
        <div className="muted">{run.waiting}</div>
      ) : null}
    </div>
  )
}

// MapRunItems links the items of a finished map run to their children,
// the failed ones first, each with why it failed.
function MapRunItems({ map }: { map: MapExpansion }) {
  const started = map.items.filter((it) => it.child_id)
  const failed = started.filter((it) => it.status === 'failed')
  const rest = started.filter((it) => it.status !== 'failed')
  const link = (it: MapItem) => (
    <Link to={workflowRunPath(it.child_id!)} title={it.child_id}>
      <b>{it.key}</b>
    </Link>
  )
  return (
    <div className="map-items">
      {failed.map((it) => (
        <div key={it.key}>
          {link(it)} <Status status={it.status} /> {it.attention && <OneLine a={it.attention} />}
        </div>
      ))}
      {rest.length > 0 && (
        <div className="muted">
          {failed.length ? 'other items: ' : 'items: '}
          {rest.map((it, i) => (
            <span key={it.key}>
              {i > 0 && ', '}
              {link(it)} ({it.status})
            </span>
          ))}
        </div>
      )}
    </div>
  )
}

function finished(r: NodeRun): boolean {
  return !!r.finished_at && !r.finished_at.startsWith('0001-')
}

export function Timeline({ detail, selected, onSelect }: { detail: WorkflowRunDetail; selected: Selection | null; onSelect: (s: Selection) => void }) {
  const id = detail.workflow_run.id
  const isPicked = (node: string) => selected?.run === id && selected.node === node
  const runs = detail.node_runs
  const cur = currentRun(detail)
  const fail = detail.workflow_run.status === 'running' ? detail.state?.failure : undefined
  const kind = (n: string) => detail.workflow.nodes.find((d) => d.id === n)?.type
  // a map keeps the expansion of its last node run only
  const lastNodeRun = (n: string) => Math.max(...runs.filter((r) => r.node === n).map((r) => r.number))
  const mapOf = (r: NodeRun) => (r.number === lastNodeRun(r.node) ? detail.maps.find((m) => m.node === r.node) : undefined)
  // newest first; runs that started at the same time keep their order
  const history = runs
    .map((r, i) => ({ r, i }))
    .filter(({ r }) => finished(r))
    .sort((a, b) => b.r.started_at.localeCompare(a.r.started_at) || b.i - a.i)
    .map(({ r }) => r)
  return (
    <div className="timeline">
      {cur && !finished(cur) && (
        <>
          <h2>Now</h2>
          <div className="now-list">
            <NowCard detail={detail} run={cur} a={attentionOf(detail.workflow_run)} picked={isPicked(cur.node)} onSelect={() => onSelect({ run: id, node: cur.node })} />
          </div>
        </>
      )}
      <h2>History</h2>
      <table>
        <thead>
          <tr>
            <th>Start</th>
            <th>Node#number</th>
            <th>Port</th>
            <th>Took</th>
            <th>Edge</th>
            <th className="grow">Details</th>
          </tr>
        </thead>
        <tbody>
          {history.map((r) => {
            const failed = isFailed(r)
            const blocking = failed && !!fail && fail.node === r.node && fail.number === r.number
            const rec = failed && !blocking ? recoveredIn(runs, r) : undefined
            const map = mapOf(r)
            const cls = ['hist', failed ? 'err' : '', rec !== undefined ? 'recovered' : '', blocking ? 'cause' : '', 'selectable', isPicked(r.node) ? 'picked' : ''].filter(Boolean).join(' ')
            return (
              <tr key={`${r.node}#${r.number}`} className={cls} onClick={() => onSelect({ run: id, node: r.node })}>
                <td>
                  <Time at={r.started_at} />
                </td>
                <td>
                  <code>
                    {r.node}#{r.number}
                  </code>
                  <Kind kind={kind(r.node)} />
                  {blocking && <span className="tag now">blocking now</span>}
                  {rec !== undefined && <span className="tag rec">recovered in #{rec}</span>}
                </td>
                <td>{r.port && <span className={'pill ' + (failed ? 'p-err' : 'p-ok')}>{r.port}</span>}</td>
                <td className="since">{took(r.started_at, r.finished_at)}</td>
                <td>{r.edge}</td>
                <td>
                  {r.error && (blocking ? <b>{r.error}</b> : <span className="errtxt">{r.error}</span>)}
                  {map && <MapRunItems map={map} />}
                  {r.links?.map((l) => (
                    <span key={l.url} className="act">
                      <LinkIcon link={l} />
                      <a href={l.url} target="_blank" rel="noreferrer">
                        {l.label}
                      </a>
                    </span>
                  ))}
                </td>
              </tr>
            )
          })}
        </tbody>
      </table>
    </div>
  )
}
