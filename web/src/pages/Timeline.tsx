// The Timeline tab: a Now card and the node runs, newest first (R8).
import type { InstanceDetail, MapExpansion, NodeRun } from '../api'
import { formatTime } from '../api'
import { summaryLine } from '../attention'
import { Link, LinkIcon, Status } from '../components'
import { instancePath } from '../router'

function duration(r: NodeRun): string {
  if (!r.finished_at || r.finished_at.startsWith('0001-')) return ''
  const ms = new Date(r.finished_at).getTime() - new Date(r.started_at).getTime()
  if (!(ms >= 0)) return ''
  if (ms < 1000) return `${ms}ms`
  const s = Math.round(ms / 1000)
  return s < 60 ? `${s}s` : s < 3600 ? `${Math.floor(s / 60)}m ${s % 60}s` : `${Math.floor(s / 3600)}h ${Math.floor((s % 3600) / 60)}m`
}

function ItemsTable({ map }: { map: MapExpansion }) {
  return (
    <table>
      <thead>
        <tr>
          <th>Key</th>
          <th>Child</th>
          <th>Status</th>
          <th>Attention</th>
          <th>Since</th>
        </tr>
      </thead>
      <tbody>
        {map.items.map((it) => (
          <tr key={it.key}>
            <td>{it.key}</td>
            <td>{it.child_id ? <Link to={instancePath(it.child_id)}>{it.child_id}</Link> : <span className="muted">—</span>}</td>
            <td>
              <Status status={it.status} />
            </td>
            <td>
              {it.attention ? (
                <>
                  <Status status={it.attention.state} /> <span className="muted">{summaryLine(it.attention)}</span>
                </>
              ) : it.needs.length > 0 && !it.child_id ? (
                <span className="muted">needs {it.needs.join(', ')}</span>
              ) : null}
            </td>
            <td>{formatTime(it.attention?.since)}</td>
          </tr>
        ))}
      </tbody>
    </table>
  )
}

function NowCard({ detail }: { detail: InstanceDetail }) {
  const inst = detail.instance
  const cur = detail.state?.node
  if (inst.status !== 'running') {
    return (
      <section className="now-card">
        <h3>Now</h3>
        <p>
          <Status status={inst.status} /> {inst.error && <span className="error">{inst.error}</span>}
        </p>
      </section>
    )
  }
  const map = detail.maps.find((m) => m.node === cur)
  const def = detail.definition.nodes.find((n) => n.id === cur)
  return (
    <section className="now-card">
      <h3>Now</h3>
      <p>
        {cur ? (
          <>
            <strong>{cur}</strong>
            {def ? <span className="muted"> ({def.type})</span> : null}
          </>
        ) : (
          <span className="muted">no current node</span>
        )}
        {inst.attention && (
          <>
            {' '}
            <Status status={inst.attention.state} /> <span className="muted">{summaryLine(inst.attention)}</span>
          </>
        )}
      </p>
      {map && <ItemsTable map={map} />}
    </section>
  )
}

export function Timeline({ detail }: { detail: InstanceDetail }) {
  const chrono = [...detail.node_runs].sort((a, b) => a.started_at.localeCompare(b.started_at))
  const num = new Map(chrono.map((r, i) => [`${r.node}#${r.visit}`, i + 1]))
  const fail = detail.state?.failure
  const kind = (n: string) => detail.definition.nodes.find((d) => d.id === n)?.type ?? ''
  const runs = [...chrono].reverse()
  return (
    <div className="timeline">
      <NowCard detail={detail} />
      <table>
        <thead>
          <tr>
            <th>#</th>
            <th>Started</th>
            <th>Node</th>
            <th>Kind</th>
            <th>Status</th>
            <th>Port</th>
            <th>Duration</th>
            <th>Edge</th>
            <th>Details</th>
          </tr>
        </thead>
        <tbody>
          {runs.map((r) => {
            const n = num.get(`${r.node}#${r.visit}`) ?? 0
            const failed = r.status === 'failed' || !!r.error
            const blocking = !!fail && fail.node === r.node && fail.visit === r.visit
            const next = failed && !blocking ? chrono[n] : undefined
            return (
              <tr key={`${r.node}#${r.visit}`} className={blocking ? 'run-blocking' : failed ? 'run-failed' : ''}>
                <td>{n}</td>
                <td>{formatTime(r.started_at)}</td>
                <td>
                  {r.node}#{r.visit}
                </td>
                <td>{kind(r.node)}</td>
                <td>
                  <Status status={r.status} />
                </td>
                <td>{r.port}</td>
                <td>{duration(r)}</td>
                <td>{r.edge}</td>
                <td>
                  {r.links?.map((l) => (
                    <LinkIcon key={l.url} link={l} />
                  ))}
                  {failed && (
                    <>
                      {blocking ? (
                        <span className="run-mark blocking">blocking now</span>
                      ) : next ? (
                        <span className="run-mark recovered">recovered in #{n + 1}</span>
                      ) : null}{' '}
                      {r.error && <s className="error">{r.error}</s>}
                    </>
                  )}
                </td>
              </tr>
            )
          })}
        </tbody>
      </table>
    </div>
  )
}
