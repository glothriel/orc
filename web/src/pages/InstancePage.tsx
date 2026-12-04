import { useEffect, useMemo, useState } from 'react'
import { Background, Controls, ReactFlow, type Node } from '@xyflow/react'
import { type Instance, type InstanceDetail, enc, formatTime, postJSON } from '../api'
import { Link, Status } from '../components'
import { buildGraph, nodeTypes } from '../graph/build'
import { type Layout, layout, structureKey } from '../graph/layout'
import type { ItemData } from '../graph/nodes'
import { NodePanel } from '../NodePanel'
import { instancePath, navigate } from '../router'
import { useChats } from '../useChats'
import { useInstance } from '../useInstance'
import { ChatTable } from './Chats'
import { Banner } from './Banner'
import { Timeline } from './Timeline'

export function InstancePage({ id }: { id: string }) {
  const { detail, error, live } = useInstance(id)
  const [tab, setTab] = useState<'timeline' | 'graph'>('timeline')
  const [selected, setSelected] = useState<string | null>(null)
  const [lay, setLay] = useState<{ key: string; layout: Layout } | null>(null)

  // the layout is computed once per graph shape, not on status changes
  const key = detail ? structureKey(detail.definition, detail.maps) : ''
  useEffect(() => {
    if (!detail || lay?.key === key) return
    let cancelled = false
    layout(detail.definition, detail.maps).then((l) => {
      if (!cancelled) setLay({ key, layout: l })
    })
    return () => {
      cancelled = true
    }
    // detail changes on every update; key captures what the layout uses
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key])

  const graph = useMemo(
    () => (detail && lay ? buildGraph(detail, lay.layout, selected) : null),
    [detail, lay, selected],
  )

  if (error && !detail) return <main className="page error">{error}</main>
  if (!detail) return <main className="page muted">Loading…</main>

  const inst = detail.instance
  const node = selected ? detail.definition.nodes.find((n) => n.id === selected) : undefined
  const onNodeClick = (_: unknown, n: Node) => {
    if (n.type === 'item') {
      const child = (n.data as ItemData).child
      if (child) navigate(instancePath(child))
      return
    }
    setSelected(n.id)
  }

  return (
    <main className="instance">
      <header className="instance-head">
        <h1>{inst.id}</h1>
        <Status status={inst.status} />
        <span className="muted">
          {inst.definition}
          {inst.subject ? ` · ${inst.subject}` : ''} · started {formatTime(inst.created_at)}
        </span>
        {inst.links?.map((l) => (
          <a key={l.url} className="ext" href={l.url} title={l.label} target="_blank" rel="noreferrer">
            ↗
          </a>
        ))}
        <InstanceActions inst={inst} interrupting={!!detail.state?.interrupted} />
        {inst.parent_id && (
          <span className="breadcrumb">
            <Link to={instancePath(inst.parent_id)}>{inst.parent_id}</Link>
            {inst.parent_node ? ` › ${inst.parent_node}${inst.key ? ' [' + inst.key + ']' : ''}` : ''} › {inst.id}
          </span>
        )}
        <Budgets detail={detail} />
        <span className={'live ' + (live ? 'on' : 'off')} title="live updates">
          {live ? '● live' : '○ reconnecting'}
        </span>
      </header>
      <Banner detail={detail} />
      <InstanceChats id={id} />
      <nav className="tabs">
        <button className={tab === 'timeline' ? 'active' : ''} onClick={() => setTab('timeline')}>
          Timeline
        </button>
        <button className={tab === 'graph' ? 'active' : ''} onClick={() => setTab('graph')}>
          Graph
        </button>
      </nav>
      {tab === 'timeline' && (
        <div className="instance-body">
          <div className="timeline-pane">
            <Timeline detail={detail} />
          </div>
        </div>
      )}
      {tab === 'graph' && (
      <div className="instance-body">
        <div className="graph">
          {graph && (
            <ReactFlow
              key={id}
              nodes={graph.nodes}
              edges={graph.edges}
              nodeTypes={nodeTypes}
              onNodeClick={onNodeClick}
              onPaneClick={() => setSelected(null)}
              nodesDraggable={false}
              nodesConnectable={false}
              fitView
              minZoom={0.2}
              proOptions={{ hideAttribution: true }}
            >
              <Background />
              <Controls showInteractive={false} />
            </ReactFlow>
          )}
        </div>
        {node && <NodePanel key={node.id} detail={detail} node={node} onClose={() => setSelected(null)} />}
      </div>
      )}
    </main>
  )
}

// Budgets shows each budget as name used/max, red when full.
function Budgets({ detail }: { detail: InstanceDetail }) {
  const used = detail.state?.budgets ?? {}
  const items = detail.definition.nodes
    .filter((n) => n.budget && n.budget_max)
    .map((n) => ({ name: n.budget as string, max: n.budget_max as number }))
    .filter((b, i, all) => all.findIndex((x) => x.name === b.name) === i)
  if (items.length === 0) return null
  return (
    <span className="budgets">
      {items.map((b) => {
        const u = used[b.name] ?? 0
        return (
          <span key={b.name} className={'budget' + (u >= b.max ? ' full' : '')}>
            {b.name} {u}/{b.max}
          </span>
        )
      })}
    </span>
  )
}

// The stop actions of a running instance (POST /api/instances/{id}/interrupt
// and /terminate), each confirmed first. The view follows the change
// through the live updates; an error (404, 409: already ended) is shown.
const stopActions = {
  interrupt: {
    label: 'Interrupt',
    confirm:
      "Interrupt this instance? The node in progress leaves through the port 'interrupted' and the workflow's " +
      "interrupted handler runs, if it has one; its map children are interrupted too. The instance then ends interrupted.",
  },
  terminate: {
    label: 'Terminate',
    confirm:
      'Terminate this instance? It stops immediately, for good: no handler runs, the work in progress is cancelled ' +
      'and its map children are terminated too. The instance ends terminated.',
  },
} as const

function InstanceActions({ inst, interrupting }: { inst: Instance; interrupting: boolean }) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  if (inst.status !== 'running') return null
  const stop = (action: keyof typeof stopActions) => {
    if (!window.confirm(stopActions[action].confirm)) return
    setBusy(true)
    setError('')
    postJSON<Instance>(`/api/instances/${enc(inst.id)}/${action}`, {})
      .catch((e: Error) => setError(`${stopActions[action].label}: ${e.message}`))
      .finally(() => setBusy(false))
  }
  return (
    <span className="instance-actions">
      {interrupting ? (
        <span className="status status-interrupted" title="the instance took an interrupt: its interrupted handler runs">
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

// InstanceChats is the instance's Chats tab: collapsed, with the count.
function InstanceChats({ id }: { id: string }) {
  const { list } = useChats(id)
  if (!list || list.length === 0) return null
  return (
    <details className="instance-chats">
      <summary>Chats ({list.length})</summary>
      <ChatTable list={list} showInstance={false} />
    </details>
  )
}
