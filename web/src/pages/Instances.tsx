import { useEffect, useState } from 'react'
import { type Instance, formatTime, getJSON } from '../api'
import { type AttentionFilter, attentionFilters, attentionOf, matchesFilter, summaryLine } from '../attention'
import { Link, Status } from '../components'
import { instancePath, navigate } from '../router'

export function InstancesPage() {
  const [filter, setFilter] = useState<AttentionFilter>('open')
  const [list, setList] = useState<Instance[] | null>(null)
  const [error, setError] = useState('')

  useEffect(() => {
    const ctl = new AbortController()
    const load = () =>
      getJSON<Instance[]>('/api/instances', ctl.signal)
        .then((l) => {
          setList(l)
          setError('')
        })
        .catch((e: Error) => {
          if (!ctl.signal.aborted) setError(e.message)
        })
    load()
    const timer = window.setInterval(load, 5000)
    return () => {
      ctl.abort()
      window.clearInterval(timer)
    }
  }, [])

  const shown = list === null ? [] : list.filter((i) => matchesFilter(i, filter))

  return (
    <main className="page">
      <div className="toolbar">
        <h1>Instances</h1>
        <label>
          Show{' '}
          <select value={filter} onChange={(e) => setFilter(e.target.value as AttentionFilter)}>
            {attentionFilters.map((f) => (
              <option key={f.value} value={f.value}>
                {f.label}
              </option>
            ))}
          </select>
        </label>
      </div>
      {error && <p className="error">{error}</p>}
      {list === null ? (
        <p className="muted">Loading…</p>
      ) : shown.length === 0 ? (
        <p className="muted">No instances.</p>
      ) : (
        <table>
          <thead>
            <tr>
              <th>ID</th>
              <th>Definition</th>
              <th>Subject</th>
              <th>State</th>
              <th>Since</th>
            </tr>
          </thead>
          <tbody>
            {shown.map((i) => {
              const a = attentionOf(i)
              const link = i.links?.[0]
              return (
                <tr key={i.id} className="row-link" onClick={() => navigate(instancePath(i.id))}>
                  <td>
                    <Link to={instancePath(i.id)}>{i.id}</Link>
                  </td>
                  <td>{i.definition}</td>
                  <td>
                    {i.subject}
                    {link && (
                      <a
                        className="ext"
                        href={link.url}
                        title={link.label}
                        target="_blank"
                        rel="noreferrer"
                        onClick={(e) => e.stopPropagation()}
                      >
                        ↗
                      </a>
                    )}
                  </td>
                  <td>
                    <Status status={a.state} /> <span className="muted small">{summaryLine(a)}</span>
                  </td>
                  <td>{formatTime(a.since)}</td>
                </tr>
              )
            })}
          </tbody>
        </table>
      )}
    </main>
  )
}
