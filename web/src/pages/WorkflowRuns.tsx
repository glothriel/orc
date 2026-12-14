import { useEffect, useState } from 'react'
import { type WorkflowRun, getJSON } from '../api'
import { attentionOf } from '../attention'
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

const sizes = [15, 30, 50, 100]

// pageLinks: the page numbers to show, with null for a gap.
function pageLinks(cur: number, last: number): (number | null)[] {
  const keep = new Set([1, last, cur - 1, cur, cur + 1].filter((n) => n >= 1 && n <= last))
  const out: (number | null)[] = []
  let prev = 0
  for (const n of [...keep].sort((x, y) => x - y)) {
    if (n - prev > 1) out.push(null)
    out.push(n)
    prev = n
  }
  return out
}

// isActive tells whether the workflow run or a child is working, waiting or blocked.
function isActive(i: WorkflowRun): boolean {
  const s = attentionOf(i).state
  return s === 'working' || s === 'waiting' || s === 'blocked' || (i.children ?? []).some(isActive)
}

export function WorkflowRunsPage() {
  const [page, setPage] = useState(1)
  const [size, setSize] = useState(15)
  const [total, setTotal] = useState(0)
  const [archived, setArchived] = useState(false)
  const [list, setList] = useState<WorkflowRun[] | null>(null)
  const [error, setError] = useState('')
  const [attempt, setAttempt] = useState(0)
  // the user's choice per workflow run ID: true opened, false collapsed
  const [opened, setOpened] = useState<Record<string, boolean>>({})

  useEffect(() => {
    const ctl = new AbortController()
    const load = () =>
      getJSON<{ items: WorkflowRun[]; total: number }>(`/api/workflow-runs?tree=1&page=${page}&size=${size}` + (archived ? '&archived=1' : ''), ctl.signal)
        .then((l) => {
          const last = Math.max(1, Math.ceil(l.total / size))
          if (l.items.length === 0 && l.total > 0 && page > last) {
            setPage(last)
            return
          }
          setList(l.items)
          setTotal(l.total)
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
  }, [archived, page, size, attempt])

  const shown = list ?? []
  const now = useNow(shown.some(isActive))
  const last = Math.max(1, Math.ceil(total / size))

  const rows = (i: WorkflowRun, depth: number): React.ReactNode[] => {
    const kids = i.children ?? []
    const a = attentionOf(i)
    const open = opened[i.id] ?? a.state !== 'done'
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
        <label className="archived-toggle">
          <input type="checkbox" checked={archived} onChange={(e) => { setArchived(e.target.checked); setPage(1) }} /> Show archived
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
      ) : total === 0 ? (
        <div className="empty">
          <b>No workflow runs yet</b>
          <p className="muted">A workflow run starts when a trigger matches an event, for example a label on a GitHub issue.</p>
        </div>
      ) : (
        <>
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
        <div className="pager">
          <button disabled={page <= 1} onClick={() => setPage(page - 1)}>‹ Prev</button>
          {pageLinks(page, last).map((n, k) =>
            n === null ? (
              <span key={'g' + k} className="muted">…</span>
            ) : (
              <button key={n} className={'page-link' + (n === page ? ' on' : '')} aria-current={n === page ? 'page' : undefined} onClick={() => setPage(n)}>
                {n}
              </button>
            ),
          )}
          <button disabled={page >= last} onClick={() => setPage(page + 1)}>Next ›</button>
          <span className="muted pager-total">{total} workflow runs</span>
          <label className="muted">
            Per page{' '}
            <select value={size} onChange={(e) => { setSize(Number(e.target.value)); setPage(1) }}>
              {sizes.map((n) => (
                <option key={n} value={n}>{n}</option>
              ))}
            </select>
          </label>
        </div>
        </>
      )}
    </main>
  )
}
