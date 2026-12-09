import { useEffect, useState } from 'react'
import { type WorkflowRun, getJSON } from '../api'
import { type AttentionFilter, attentionFilters, attentionOf, matchesFilter } from '../attention'
import { OneLine } from '../AttentionLine'
import { Link, LinkIcon, Status, Time } from '../components'
import { duration, useNow } from '../time'
import { workflowRunPath, navigate } from '../router'

const countOrder = ['blocked', 'failed', 'waiting', 'working', 'done'] as const

function counters(i: WorkflowRun): string {
  return countOrder
    .filter((s) => i.counts?.[s])
    .map((s) => `${i.counts?.[s]} ${s}`)
    .join(' · ')
}

// anyMatch: the workflow run or a descendant matches the chip.
function anyMatch(i: WorkflowRun, f: AttentionFilter): boolean {
  return matchesFilter(i, f) || (i.children ?? []).some((c) => anyMatch(c, f))
}

// descMatch: a descendant matches the chip.
function descMatch(i: WorkflowRun, f: AttentionFilter): boolean {
  return (i.children ?? []).some((c) => anyMatch(c, f))
}

export function WorkflowRunsPage() {
  const [filter, setFilter] = useState<AttentionFilter>('all')
  const [archived, setArchived] = useState(false)
  const [list, setList] = useState<WorkflowRun[] | null>(null)
  const [error, setError] = useState('')
  const [attempt, setAttempt] = useState(0)
  const now = useNow()
  // the user's choice per workflow run ID: true opened, false collapsed
  const [opened, setOpened] = useState<Record<string, boolean>>({})

  useEffect(() => {
    const ctl = new AbortController()
    const load = () =>
      getJSON<WorkflowRun[]>('/api/workflow-runs?tree=1' + (archived ? '&archived=1' : ''), ctl.signal)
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
  }, [archived, attempt])

  const all = list ?? []
  const shown = all.filter((i) => anyMatch(i, filter))
  const needs = all.filter((i) => anyMatch(i, 'needs')).length

  const rows = (i: WorkflowRun, depth: number): React.ReactNode[] => {
    const kids = i.children ?? []
    const a = attentionOf(i)
    // under 'all' every descendant matches, so a done parent collapses instead
    const open = opened[i.id] ?? (filter === 'all' ? a.state !== 'done' : descMatch(i, filter))
    const c = counters(i)
    const out: React.ReactNode[] = [
      <tr key={i.id} className={'row-link' + (depth > 0 ? ' child-row' : '') + (a.state === 'waiting' || a.state === 'blocked' ? ' needs-you' : '')} onClick={() => navigate(workflowRunPath(i.id))}>
        <td style={{ paddingLeft: depth ? 10 + depth * 22 : undefined }}>
          <span className="nowrap">
            {kids.length > 0 ? (
              <button
                className="toggle"
                aria-label={open ? 'Collapse' : 'Expand'}
                aria-expanded={open}
                onClick={(e) => {
                  e.stopPropagation()
                  setOpened({ ...opened, [i.id]: !open })
                }}
              >
                {open ? '▾' : '▸'}
              </button>
            ) : (
              <span className="toggle spacer" />
            )}
            <Link to={workflowRunPath(i.id)} className="subject" title={i.id}>
              {i.subject || i.id}
            </Link>
            {i.subject_link && <LinkIcon link={i.subject_link} stopPropagation />}
            {i.archived && <span className="tag archived">archived</span>}
            {c && <span className="counts">{c}</span>}
          </span>
          {i.title && <div className="muted small">{i.title}</div>}
        </td>
        <td>{i.workflow}</td>
        <td>
          <div className="status-cell">
            <Status status={a.state} />
            <span className="attn-line">
              <OneLine a={a} />
            </span>
          </div>
        </td>
        <td>
          <Time at={i.created_at} />
        </td>
        <td className="since">{duration(i.created_at, a.state === 'working' || a.state === 'waiting' || a.state === 'blocked' ? undefined : i.updated_at, now)}</td>
      </tr>,
    ]
    if (open) for (const k of kids) out.push(...rows(k, depth + 1))
    return out
  }

  return (
    <main className="page">
      <h1>Workflow runs</h1>
      <div className="chips">
        {attentionFilters.map((f) => (
          <button key={f.value} className={'chip' + (f.value === filter ? ' on' : '')} onClick={() => setFilter(f.value)}>
            {f.label}
            {f.value === 'needs' && list !== null ? ` (${needs})` : ''}
          </button>
        ))}
        <label className="archived-toggle">
          <input type="checkbox" checked={archived} onChange={(e) => setArchived(e.target.checked)} /> Show archived
        </label>
      </div>
      {error && (
        <div className="error error-box">
          Could not load the workflow runs: {error}{' '}
          <button onClick={() => setAttempt(attempt + 1)}>Retry</button>
        </div>
      )}
      {list === null ? (
        error ? null : (
          <div className="skeleton">
            <p className="muted">Loading workflow runs…</p>
            {[0, 1, 2, 3].map((i) => (
              <div key={i} className="skel-row" />
            ))}
          </div>
        )
      ) : shown.length === 0 ? (
        <div className="empty">
          <b>No workflow runs yet</b>
          <p className="muted">A workflow run starts when a trigger matches an event, for example a label on a GitHub issue.</p>
        </div>
      ) : (
        <table>
          <thead>
            <tr>
              <th>Subject</th>
              <th>Workflow</th>
              <th className="grow">Status</th>
              <th>Created</th>
              <th>Duration</th>
            </tr>
          </thead>
          <tbody>
            {shown.flatMap((i) => rows(i, 0))}
          </tbody>
        </table>
      )}
    </main>
  )
}
