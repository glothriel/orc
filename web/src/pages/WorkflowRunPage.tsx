import { useEffect, useState } from 'react'
import { type WorkflowRun, type WorkflowRunDetail, enc, getJSON, postJSON } from '../api'
import { Link, Menu, Status, Time } from '../components'
import { NodePanel } from '../NodePanel'
import { type Selection, defaultSelection } from '../selection'
import { GraphView } from '../graph/Graph'
import { type WorkflowRunTab, workflowRunPath } from '../router'
import { ChatsContext, type OpenChat, chatFor, useChats } from '../useChats'
import { ChatModal } from '../ChatModal'
import { useWorkflowRun } from '../useWorkflowRun'
import { Banner } from './Banner'
import { Steps } from './Steps'

export function WorkflowRunPage({ id, tab }: { id: string; tab: WorkflowRunTab }) {
  const { detail, error, live } = useWorkflowRun(id)
  const [picked, setPicked] = useState<Selection | null>(null)
  // the workflow run whose details sheet is open (narrow screens); another run starts closed
  const [sheetFor, setSheetFor] = useState<string | null>(null)
  const sheetOpen = sheetFor === id
  // the chat modal: the node it is open for; the page owns the state
  const [modal, setModal] = useState<{ run: string; node: string } | null>(null)
  const openChat = (run: string, node: string) => setModal({ run, node })
  const { list: chatList } = useChats(id, { tree: true })

  if (error && !detail) return <main className="page error">{error}</main>
  if (!detail) return <main className="page muted">Loading…</main>

  const inst = detail.workflow_run
  const selection = picked ?? defaultSelection(detail)
  return (
    <main className="page">
      {inst.parent_id && <Crumbs inst={inst} />}
      <h1>
        {inst.subject || inst.id}
        {inst.title && <span className="title"> {inst.title}</span>}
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
        {!live && (
          <span className="live off" title="live updates are lost; reconnecting">
            ○ reconnecting
          </span>
        )}
      </div>
      <Banner detail={detail} />
      <nav className="tabs">
        <Link to={workflowRunPath(id)} className={'tab' + (tab === 'steps' ? ' on' : '')}>
          Steps
        </Link>
        <Link to={workflowRunPath(id, 'graph')} className={'tab' + (tab === 'graph' ? ' on' : '')}>
          Graph
        </Link>
      </nav>
      <ChatsContext.Provider value={chatList}>
      <div className="runwrap">
        <div className={'runmain' + (sheetOpen ? ' sheet-open' : '')}>
          {tab === 'graph' ? (
            <GraphView detail={detail} selected={selection?.run === id ? selection.node : null} onSelect={(node) => {
                setPicked({ run: id, node })
                setSheetFor(id)
              }}
            />
          ) : (
            <Steps detail={detail} selected={selection} onSelect={(s) => {
                setPicked(s)
                setSheetFor(id)
              }}
              depth={0} openChat={openChat} />
          )}
        </div>
        <aside className={'side' + (sheetOpen ? ' open' : '')}>
          <button className="sheet-close" onClick={() => setSheetFor(null)} aria-label="Close details">
            ✕
          </button>
          {selection ? (
            <PanelOf key={selection.run + '/' + selection.node} selection={selection} openChat={openChat} />
          ) : (
            <div className="empty">
              <b>No step selected</b>
              <p className="muted">Click a step, or a node in the graph, to see its node runs, output and transcript.</p>
            </div>
          )}
        </aside>
      </div>
      </ChatsContext.Provider>
      {modal && (
        <ChatModal
          key={modal.run + '/' + modal.node}
          run={modal.run}
          node={modal.node}
          chat={chatFor(chatList, modal.run, modal.node)}
          onClose={() => setModal(null)}
        />
      )}
    </main>
  )
}

// PanelOf loads the workflow run of the selection and shows its node.
function PanelOf({ selection, openChat }: { selection: Selection; openChat: OpenChat }) {
  const { detail, error } = useWorkflowRun(selection.run)
  const node = detail?.workflow.nodes.find((n) => n.id === selection.node)
  if (!detail || !node) return <p className="muted">{error || 'Loading…'}</p>
  return <NodePanel detail={detail} node={node} openChat={openChat} />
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
  // the result of our own archive call, until the workflow run itself says otherwise
  // (archiving emits no live update)
  const [own, setOwn] = useState<{ from: boolean; to: boolean } | null>(null)
  const running = inst.status === 'running'
  const archived = own && own.from === !!inst.archived ? own.to : !!inst.archived
  // an ended child has no menu
  if (!running && inst.parent_id) return null
  const stop = (action: keyof typeof stopActions) => {
    if (!window.confirm(stopActions[action].confirm)) return
    setBusy(true)
    setError('')
    postJSON<WorkflowRun>(`/api/workflow-runs/${enc(inst.id)}/${action}`, {})
      .catch((e: Error) => setError(`${stopActions[action].label}: ${e.message}`))
      .finally(() => setBusy(false))
  }
  // archives or unarchives a finished root (POST /api/workflow-runs/{id}/archive
  // and /unarchive), confirmed first
  const archive = (action: 'archive' | 'unarchive') => {
    if (action === 'archive' && !window.confirm('Archive this workflow run? It leaves the workflow run list until you unarchive it.')) return
    setBusy(true)
    setError('')
    postJSON<WorkflowRun>(`/api/workflow-runs/${enc(inst.id)}/${action}`, {})
      .then((i) => setOwn({ from: !!inst.archived, to: !!i.archived }))
      .catch((e: Error) => setError(`${action === 'archive' ? 'Archive' : 'Unarchive'}: ${e.message}`))
      .finally(() => setBusy(false))
  }
  const items = running
    ? [
        ...(interrupting
          ? []
          : [{ label: stopActions.interrupt.label, onClick: () => stop('interrupt'), title: "stop through the workflow's interrupted handler" }]),
        { label: stopActions.terminate.label, onClick: () => stop('terminate'), danger: true, title: 'stop at once, with no handler' },
      ]
    : [{ label: archived ? 'Unarchive' : 'Archive', onClick: () => archive(archived ? 'unarchive' : 'archive') }]
  return (
    <span className="workflow-run-actions">
      {running && interrupting && (
        <span className="status status-interrupted" title="the workflow run took an interrupt: its interrupted handler runs">
          interrupting…
        </span>
      )}
      {archived && <span className="tag archived">archived</span>}
      <Menu label="Workflow run actions" disabled={busy} items={items} />
      {error && <span className="error small">{error}</span>}
    </span>
  )
}
