import { useEffect, useState } from 'react'
import { type WorkerInfo, getJSON } from '../api'
import { formatTime } from '../time'

export function WorkersPage() {
  const [workers, setWorkers] = useState<WorkerInfo[] | null>(null)
  const [error, setError] = useState('')

  useEffect(() => {
    const ctl = new AbortController()
    const load = () =>
      getJSON<WorkerInfo[]>('/api/workers', ctl.signal)
        .then((l) => {
          setWorkers(l)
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

  return (
    <main className="page">
      <h1>Workers</h1>
      {error && <p className="error">{error}</p>}
      {workers === null ? (
        <p className="muted">Loading…</p>
      ) : workers.length === 0 ? (
        <p className="muted">No worker has connected yet.</p>
      ) : (
        <table>
          <thead>
            <tr>
              <th>ID</th>
              <th>Connected</th>
              <th>Active jobs</th>
              <th>Repositories</th>
              <th>Agents</th>
              <th>Version</th>
              <th>Last seen</th>
            </tr>
          </thead>
          <tbody>
            {workers.map((e) => (
              <tr key={e.id}>
                <td>{e.id}</td>
                <td>
                  <span className={'status status-' + (e.connected ? 'done' : 'failed')}>{e.connected ? 'yes' : 'no'}</span>
                </td>
                <td>{e.active_jobs}</td>
                <td>{e.repos.join(', ')}</td>
                <td>{e.agents.join(', ')}</td>
                <td>{e.version}</td>
                <td>{formatTime(e.last_seen)}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </main>
  )
}
