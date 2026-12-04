// Custom React Flow nodes: a definition node, a map "stack" before its
// expansion, a map group after it and the items inside the group.
import { Handle, Position, type Node, type NodeProps } from '@xyflow/react'

export type StepData = {
  label: string
  kind: string
  status: string
  visits: number
  budget?: string
  current: boolean
  attention?: string
  blocking: boolean
  dimmed: boolean
  recovered: number
}
export type StackData = StepData & { run: string }
export type GroupData = StepData & { run: string; done: number; total: number }
export type ItemData = { label: string; status: string; group?: string; attempt?: number; child?: string }

export type StepNode = Node<StepData, 'step'>
export type StackNode = Node<StackData, 'stack'>
export type GroupNode = Node<GroupData, 'mapgroup'>
export type ItemNode = Node<ItemData, 'item'>

function Badges({ d }: { d: StepData }) {
  return (
    <span className="badges">
      {d.visits > 0 && (
        <span className="badge" title="visits">
          ×{d.visits}
        </span>
      )}
      {d.recovered > 0 && (
        <span className="badge badge-failed" title="failed visits that recovered">
          ✗{d.recovered}
        </span>
      )}
      {d.budget && (
        <span className="badge" title="budget used / max">
          {d.budget}
        </span>
      )}
    </span>
  )
}

// cls is the class list of a definition node: status, attention color of the
// current node, red for the blocking failure, dimmed when never visited.
function cls(base: string, d: StepData): string {
  return [
    base,
    `st-${d.status}`,
    d.current ? 'current' : '',
    d.attention ? `att-${d.attention}` : '',
    d.blocking ? 'blocking' : '',
    d.dimmed ? 'dimmed' : '',
  ]
    .filter(Boolean)
    .join(' ')
}

function Handles() {
  return (
    <>
      <Handle type="target" position={Position.Top} isConnectable={false} />
      <Handle type="source" position={Position.Bottom} isConnectable={false} />
    </>
  )
}

export function StepNodeView({ data }: NodeProps<StepNode>) {
  return (
    <div className={cls('gnode', data)}>
      <Handles />
      <div className="gnode-title">
        <span className="gnode-id">{data.label}</span>
        <Badges d={data} />
      </div>
      <div className="gnode-kind">{data.kind}</div>
    </div>
  )
}

export function StackNodeView({ data }: NodeProps<StackNode>) {
  return (
    <div className={cls('gnode stack', data)}>
      <Handles />
      <div className="gnode-title">
        <span className="gnode-id">{data.label}</span>
        <Badges d={data} />
      </div>
      <div className="gnode-kind">
        map → <b>{data.run}</b> · expands at runtime
      </div>
    </div>
  )
}

export function GroupNodeView({ data }: NodeProps<GroupNode>) {
  return (
    <div className={cls('mapgroup', data)}>
      <Handles />
      <div className="gnode-title">
        <span className="gnode-id">{data.label}</span>
        <span className="gnode-kind">
          map → <b>{data.run}</b> · {data.done}/{data.total} done
        </span>
        <Badges d={data} />
      </div>
    </div>
  )
}

export function ItemNodeView({ data }: NodeProps<ItemNode>) {
  return (
    <div className={`item st-${data.status}`} title={data.child ? 'open ' + data.child : data.status}>
      <Handle type="target" position={Position.Top} isConnectable={false} />
      <Handle type="source" position={Position.Bottom} isConnectable={false} />
      <span className="gnode-id">{data.label}</span>
      <span className="gnode-kind">
        {data.status}
        {data.attempt && data.attempt > 1 ? ` · #${data.attempt}` : ''}
        {data.group ? ` · ${data.group}` : ''}
      </span>
    </div>
  )
}
