import { useEffect, useMemo, useState } from 'react'
import { Background, Controls, ReactFlow, type Node } from '@xyflow/react'
import { formatTime } from '../api'
import { Link, Status } from '../components'
import { buildGraph, nodeTypes } from '../graph/build'
import { type Layout, layout, structureKey } from '../graph/layout'
import type { ItemData } from '../graph/nodes'
import { NodePanel } from '../NodePanel'
import { instancePath, navigate } from '../router'
import { useInstance } from '../useInstance'

export function InstancePage({ id }: { id: string }) {
  const { detail, error, live } = useInstance(id)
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
        {inst.parent_id && (
          <span>
            parent <Link to={instancePath(inst.parent_id)}>{inst.parent_id}</Link>
            {inst.parent_node ? ` (${inst.parent_node}${inst.key ? ' / ' + inst.key : ''})` : ''}
          </span>
        )}
        <span className={'live ' + (live ? 'on' : 'off')} title="live updates">
          {live ? '● live' : '○ reconnecting'}
        </span>
      </header>
      {inst.error && <p className="error banner">{inst.error}</p>}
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
    </main>
  )
}
