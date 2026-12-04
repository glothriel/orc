import { useEffect, useState } from 'react'
import { type Instance, getJSON } from '../api'
import { type AttentionFilter, attentionFilters, attentionOf, matchesFilter } from '../attention'
import { OneLine } from '../AttentionLine'
import { Link, LinkIcons, Since, Status } from '../components'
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

  const all = list ?? []
  const shown = all.filter((i) => matchesFilter(i, filter))
  const needs = all.filter((i) => matchesFilter(i, 'needs')).length

  return (
    <main className="page">
      <h1>Instances</h1>
      <div className="chips">
        {attentionFilters.map((f) => (
          <button key={f.value} className={'chip' + (f.value === filter ? ' on' : '')} onClick={() => setFilter(f.value)}>
            {f.label}
            {f.value === 'needs' && list !== null ? ` (${needs})` : ''}
          </button>
        ))}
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
              <th>Subject</th>
              <th>Definition</th>
              <th>Attention</th>
              <th className="grow"></th>
              <th>Since</th>
            </tr>
          </thead>
          <tbody>
            {shown.map((i) => {
              const a = attentionOf(i)
              return (
                <tr key={i.id} className="row-link" onClick={() => navigate(instancePath(i.id))}>
                  <td>
                    <span className="nowrap">
                      <Link to={instancePath(i.id)} className="subject" title={i.id}>
                        {i.subject || i.id}
                      </Link>
                      <LinkIcons links={i.links} stopPropagation />
                    </span>
                    {i.title && <div className="muted small">{i.title}</div>}
                  </td>
                  <td>{i.definition}</td>
                  <td>
                    <Status status={a.state} />
                  </td>
                  <td>
                    <OneLine a={a} />
                  </td>
                  <td>
                    <Since at={a.since} />
                  </td>
                </tr>
              )
            })}
          </tbody>
        </table>
      )}
      <p className="muted small footnote">Roots only: map children are on their parent's page.</p>
    </main>
  )
}
