import { useEffect, useState } from 'react'
import { type WorkflowRun, type WorkflowRunDetail, enc, getJSON, postJSON } from '../api'
import { Link, LinkIcons, Status, Time } from '../components'
import { GraphView } from '../graph/Graph'
import { type WorkflowRunTab, workflowRunPath } from '../router'
import { useChats } from '../useChats'
import { useWorkflowRun } from '../useWorkflowRun'
import { ChatTable } from './Chats'
import { Banner } from './Banner'
import { Timeline } from './Timeline'

export function WorkflowRunPage({ id, tab }: { id: string; tab: WorkflowRunTab }) {
  const { detail, error, live } = useWorkflowRun(id)

  if (error && !detail) return <main className="page error">{error}</main>
  if (!detail) return <main className="page muted">Loading…</main>

  const inst = detail.workflow_run
  return (
    <main className="page">
      {inst.parent_id && <Crumbs inst={inst} />}
      <h1>
        {inst.subject || inst.id}
        <LinkIcons links={inst.links} />
        {inst.title && <span className="title"> {inst.title}</span>}
        {inst.archived && <span className="tag archived">archived</span>}
      </h1>
      <div className="meta">
        <span>
          id <code>{inst.id}</code>
        </span>
        <span>
          workflow <b>{inst.workflow}</b>
        </span>
        <span>
          status <Status status={inst.status} />
        </span>
        <span>
          started <Time at={inst.created_at} />
        </span>
        <WorkflowRunActions inst={inst} interrupting={!!detail.state?.interrupted} />
        {detail.state?.interrupted_by && (
          <span title={`actor ${detail.state.interrupted_by.actor}, key ${detail.state.interrupted_by.dedupe_key}`}>
            interrupted by <b>{detail.state.interrupted_by.type}</b> on {detail.state.interrupted_by.subject}
          </span>
        )}
        <span className={'live ' + (live ? 'on' : 'off')} title="live updates">
          {live ? '● live' : '○ reconnecting'}
        </span>
      </div>
      <Budgets detail={detail} />
      <Banner detail={detail} />
      <WorkflowRunChats id={id} />
      <nav className="tabs">
        <Link to={workflowRunPath(id)} className={'tab' + (tab === 'timeline' ? ' on' : '')}>
          Timeline
        </Link>
        <Link to={workflowRunPath(id, 'graph')} className={'tab' + (tab === 'graph' ? ' on' : '')}>
          Graph
        </Link>
      </nav>
      {tab === 'graph' ? <GraphView detail={detail} /> : <Timeline detail={detail} />}
    </main>
  )
}

// Crumbs lead from a map child to its item in the parent.
function Crumbs({ inst }: { inst: WorkflowRun }) {
  const parent = useSubject(inst.parent_id as string)
  return (
    <div className="crumbs">
      <Link to={workflowRunPath(inst.parent_id as string)} title={inst.parent_id}>
        {parent || inst.parent_id}
      </Link>
      {' ▸ '}
      <code>
        {inst.parent_node}[{inst.key}]
      </code>
      {' ▸ '}this {inst.workflow}
    </div>
  )
}

// useSubject is the subject of another workflow run, "" until loaded.
function useSubject(id: string): string {
  const [subject, setSubject] = useState('')
  useEffect(() => {
    const ctl = new AbortController()
    getJSON<WorkflowRunDetail>(`/api/workflow-runs/${enc(id)}`, ctl.signal)
      .then((d) => setSubject(d.workflow_run.subject))
      .catch(() => {})
    return () => ctl.abort()
  }, [id])
  return subject
}

// Budgets shows each budget as name used/max, red when full.
function Budgets({ detail }: { detail: WorkflowRunDetail }) {
  const used = detail.state?.budgets ?? {}
  const items = detail.workflow.nodes
    .filter((n) => n.budget && n.budget_max)
    .map((n) => ({ name: n.budget as string, max: n.budget_max as number }))
    .filter((b, i, all) => all.findIndex((x) => x.name === b.name) === i)
  if (items.length === 0) return null
  return (
    <div className="budgets">
      {items.map((b) => {
        const u = used[b.name] ?? 0
        return (
          <span key={b.name} className={'budget' + (u >= b.max ? ' full' : '')}>
            {b.name} {u}/{b.max}
          </span>
        )
      })}
    </div>
  )
}

// The stop actions of a running workflow run (POST /api/workflow-runs/{id}/interrupt
// and /terminate), each confirmed first. The view follows the change
// through the live updates; an error (404, 409: already ended) is shown.
const stopActions = {
  interrupt: {
    label: 'Interrupt',
    confirm:
      "Interrupt this workflow run? The node in progress leaves through the port 'interrupted' and the workflow's " +
      "interrupted handler runs, if it has one; its map children are interrupted too. The workflow run then ends interrupted.",
  },
  terminate: {
    label: 'Terminate',
    confirm:
      'Terminate this workflow run? It stops immediately, for good: no handler runs, the work in progress is cancelled ' +
      'and its map children are terminated too. The workflow run ends terminated.',
  },
} as const

function WorkflowRunActions({ inst, interrupting }: { inst: WorkflowRun; interrupting: boolean }) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  if (inst.status !== 'running') return inst.parent_id ? null : <ArchiveAction inst={inst} />
  const stop = (action: keyof typeof stopActions) => {
    if (!window.confirm(stopActions[action].confirm)) return
    setBusy(true)
    setError('')
    postJSON<WorkflowRun>(`/api/workflow-runs/${enc(inst.id)}/${action}`, {})
      .catch((e: Error) => setError(`${stopActions[action].label}: ${e.message}`))
      .finally(() => setBusy(false))
  }
  return (
    <span className="workflow-run-actions">
      {interrupting ? (
        <span className="status status-interrupted" title="the workflow run took an interrupt: its interrupted handler runs">
          interrupting…
        </span>
      ) : (
        <button onClick={() => stop('interrupt')} disabled={busy} title="stop through the workflow's interrupted handler">
          {stopActions.interrupt.label}
        </button>
      )}
      <button className="danger" onClick={() => stop('terminate')} disabled={busy} title="stop at once, with no handler">
        {stopActions.terminate.label}
      </button>
      {error && <span className="error small">{error}</span>}
    </span>
  )
}

// ArchiveAction archives or unarchives a finished root (POST
// /api/workflow-runs/{id}/archive and /unarchive), confirmed first. The result
// is kept locally: archiving emits no live update.
function ArchiveAction({ inst }: { inst: WorkflowRun }) {
  // the result of our own call, until the workflow run itself says otherwise
  const [own, setOwn] = useState<{ from: boolean; to: boolean } | null>(null)
  const archived = own && own.from === !!inst.archived ? own.to : !!inst.archived
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const act = (action: 'archive' | 'unarchive') => {
    if (action === 'archive' && !window.confirm('Archive this workflow run? It leaves the workflow run list until you unarchive it.')) return
    setBusy(true)
    setError('')
    postJSON<WorkflowRun>(`/api/workflow-runs/${enc(inst.id)}/${action}`, {})
      .then((i) => setOwn({ from: !!inst.archived, to: !!i.archived }))
      .catch((e: Error) => setError(`${action === 'archive' ? 'Archive' : 'Unarchive'}: ${e.message}`))
      .finally(() => setBusy(false))
  }
  return (
    <span className="workflow-run-actions">
      {archived && <span className="tag archived">archived</span>}
      <button onClick={() => act(archived ? 'unarchive' : 'archive')} disabled={busy}>
        {archived ? 'Unarchive' : 'Archive'}
      </button>
      {error && <span className="error small">{error}</span>}
    </span>
  )
}

// WorkflowRunChats is the workflow run's Chats tab: collapsed, with the count.
function WorkflowRunChats({ id }: { id: string }) {
  const { list } = useChats(id)
  if (!list || list.length === 0) return null
  return (
    <details className="workflow-run-chats">
      <summary>Chats ({list.length})</summary>
      <ChatTable list={list} showWorkflowRun={false} />
    </details>
  )
}
