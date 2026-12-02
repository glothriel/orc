import { useEffect, useState } from 'react'
import { type Instance, enc, formatTime, getJSON } from '../api'
import { Link, Status } from '../components'
import { instancePath } from '../router'

const statuses = ['', 'running', 'success', 'failed', 'terminated', 'interrupted']

export function InstancesPage() {
  const [status, setStatus] = useState('')
  const [list, setList] = useState<Instance[] | null>(null)
  const [error, setError] = useState('')

  useEffect(() => {
    const ctl = new AbortController()
    const load = () =>
      getJSON<Instance[]>('/api/instances' + (status ? '?status=' + enc(status) : ''), ctl.signal)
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
  }, [status])

  return (
    <main className="page">
      <div className="toolbar">
        <h1>Instances</h1>
        <label>
          Status{' '}
          <select value={status} onChange={(e) => setStatus(e.target.value)}>
            {statuses.map((s) => (
              <option key={s} value={s}>
                {s || 'all'}
              </option>
            ))}
          </select>
        </label>
      </div>
      {error && <p className="error">{error}</p>}
      {list === null ? (
        <p className="muted">Loading…</p>
      ) : list.length === 0 ? (
        <p className="muted">No instances.</p>
      ) : (
        <table>
          <thead>
            <tr>
              <th>ID</th>
              <th>Definition</th>
              <th>Subject</th>
              <th>Status</th>
              <th>Current node</th>
              <th>Last change</th>
            </tr>
          </thead>
          <tbody>
            {list.map((i) => (
              <tr key={i.id}>
                <td>
                  <Link to={instancePath(i.id)}>{i.id}</Link>
                </td>
                <td>{i.definition}</td>
                <td>{i.subject}</td>
                <td>
                  <Status status={i.status} />
                </td>
                <td>{i.node}</td>
                <td>{formatTime(i.updated_at)}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </main>
  )
}
