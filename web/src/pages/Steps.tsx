// The Steps tab: every step (node) of a workflow run with type, status,
// duration, budget, links and side effects; a map step expands into its child
// workflow runs, to any depth (a child's detail loads only while expanded).
import { AsyncDots } from '../graph/AsyncDots'
import { useContext, useEffect, useRef, useState } from 'react'
import type { DefNode, MapItem, WorkflowRunDetail } from '../api'
import { isFailed, itemState } from '../attention'
import { nodeBudget } from '../budgets'
import { EffectList } from '../components'
import { LinkIcon, Status } from '../components'
import { nodeRunInfo, type NodeState } from '../graph/nodeRuns'
import type { Selection } from '../selection'
import { useWorkflowRun } from '../useWorkflowRun'
import { duration, useNow } from '../time'
import { ChatsContext, chatFor, type OpenChat } from '../useChats'

type Props = { detail: WorkflowRunDetail; selected: Selection | null; onSelect: (s: Selection) => void; depth: number; openChat: OpenChat }

const stateLabel: Record<NodeState, string> = { working: 'working', waiting: 'waiting', blocked: 'blocked', failnow: 'failed', ok: 'done', none: 'not run' }
const stateClass: Record<NodeState, string> = { working: 'working', waiting: 'waiting', blocked: 'blocked', failnow: 'failed', ok: 'done', none: 'none' }

// order: the nodes that ran by first start, then the ones never run.
function stepOrder(d: WorkflowRunDetail): DefNode[] {
  const first = (id: string) => d.node_runs.filter((r) => r.node === id).reduce<string | undefined>((m, r) => (m === undefined || r.started_at < m ? r.started_at : m), undefined)
  const ran = d.workflow.nodes.filter((n) => first(n.id)).sort((a, b) => (first(a.id) as string).localeCompare(first(b.id) as string))
  return [...ran, ...d.workflow.nodes.filter((n) => !first(n.id))]
}

export function Steps({ detail, selected, onSelect, depth, openChat }: Props) {
  const info = nodeRunInfo(detail)
  return (
    <div className={'steps' + (depth ? ' nested' : '')}>
      {stepOrder(detail).map((n) => (
        <StepRow key={n.id} detail={detail} node={n} state={info.nodes.get(n.id)?.state ?? 'none'} selected={selected} onSelect={onSelect} depth={depth} openChat={openChat} />
      ))}
    </div>
  )
}

function StepRow({ detail, node, state, selected, onSelect, depth, openChat }: Props & { node: DefNode; state: NodeState }) {
  const now = useNow(state === 'working' || state === 'waiting' || state === 'blocked')
  const runs = detail.node_runs.filter((r) => r.node === node.id).sort((a, b) => a.number - b.number)
  const last = runs[runs.length - 1]
  const runId = detail.workflow_run.id
  const isSel = selected?.run === runId && selected.node === node.id
  const map = node.type === 'map' ? detail.maps.find((m) => m.node === node.id) : undefined
  const [open, setOpen] = useState<boolean | null>(null)
  const expanded = map ? (open ?? (state !== 'ok' && state !== 'none')) : false
  const budget = nodeBudget(detail, node)
  const kid = nodeRunInfo(detail).nodes.get(node.id)?.asyncChildren
  const links = uniq(runs.flatMap((r) => r.links ?? []), (l) => l.url)
  const effects = runs.flatMap((r) => r.effects ?? [])
  const start = runs[0]?.started_at
  const end = last && last.status !== 'running' ? last.finished_at : undefined
  const chatList = useContext(ChatsContext)
  const hasChat = !!chatFor(chatList, runId, node.id)
  const canStart = detail.workflow_run.status === 'running' && typeof last?.output?.chat_session_id === 'string' && last.output.chat_session_id !== ''
  const canChat = !!last && (hasChat || canStart)
  const flash = useFlash(last ? `${last.number}:${last.status}` : '')
  const failed = runs.some(isFailed) && state === 'failnow'
  return (
    <>
      <div
        className={`step ${stateClass[state]}${isSel ? ' sel' : ''}${flash ? ' flash' : ''}${failed ? ' failed-step' : ''}`}
        style={{ '--ind': depth * 22 + 'px' } as React.CSSProperties}
        onClick={() => onSelect({ run: runId, node: node.id })}
      >
        <span className="caret">
          {map ? (
            <button
              className="toggle"
              aria-label={expanded ? 'Collapse' : 'Expand'}
              onClick={(e) => {
                e.stopPropagation()
                setOpen(!expanded)
              }}
            >
              {expanded ? '▾' : '▸'}
            </button>
          ) : null}
        </span>
        <span className={'dot ' + stateClass[state]} />
        <span className="step-name">
          <code>{node.id}</code>
          <span className="kind">{node.type}</span>
          {runs.length > 1 && <span className="muted small"> ×{runs.length}</span>}
        </span>
        <span className="step-status">
          {state === 'none' ? <span className="muted small">not run</span> : <Status status={stateClass[state] === 'none' ? 'none' : stateLabel[state]} />}
          {kid && <AsyncDots states={kid} />}
        </span>
        <span className="step-dur">{start ? duration(start, end, now) : ''}</span>
        <span className="step-badge">
          {budget && <span className={'budget-badge' + (budget.exhausted ? ' full' : '')} title={`budget ${budget.name}`}>{budget.used}/{budget.max}</span>}
        </span>
        <span className="step-extras">
          {links.map((l) => (
            <span key={l.url} className="step-link">
              <LinkIcon link={l} stopPropagation />
              <a href={l.url} target="_blank" rel="noreferrer" onClick={(e) => e.stopPropagation()}>
                {l.label}
              </a>
            </span>
          ))}
          <EffectList effects={effects} />
          {failed && last?.error && <span className="step-error">{last.error}</span>}
        </span>
        <span className="step-actions">
          {canChat && last && (
            <button
              className="chat-btn"
              title={hasChat ? 'open the chat with this agent' : 'a side chat with this agent'}
              onClick={(e) => {
                e.stopPropagation()
                openChat(runId, node.id)
              }}
            >
              💬 Chat
            </button>
          )}
        </span>
      </div>
      {map && expanded && map.items.map((it) => <MapItemRow key={it.key} item={it} depth={depth + 1} selected={selected} onSelect={onSelect} openChat={openChat} />)}
    </>
  )
}

function uniq<T>(xs: T[], key: (x: T) => string): T[] {
  return xs.filter((x, i) => xs.findIndex((y) => key(y) === key(x)) === i)
}

// useFlash is true for a moment after the value changes (live update).
function useFlash(v: string): boolean {
  const prev = useRef(v)
  const [on, setOn] = useState(false)
  useEffect(() => {
    if (prev.current === v) return
    prev.current = v
    const t0 = window.setTimeout(() => setOn(true), 0)
    const t1 = window.setTimeout(() => setOn(false), 4000)
    return () => {
      window.clearTimeout(t0)
      window.clearTimeout(t1)
    }
  }, [v])
  return on
}

function MapItemRow({ item, depth, selected, onSelect, openChat }: { item: MapItem; depth: number; selected: Selection | null; onSelect: (s: Selection) => void; openChat: OpenChat }) {
  const st = itemState(item)
  const [open, setOpen] = useState<boolean | null>(null)
  const expanded = open ?? (st !== 'done')
  const a = item.attention
  return (
    <>
      <div className={'step item ' + st} style={{ '--ind': depth * 22 + 'px' } as React.CSSProperties}>
        <span className="caret">
          {item.child_id && (
            <button className="toggle" aria-label={expanded ? 'Collapse' : 'Expand'} onClick={() => setOpen(!expanded)}>
              {expanded ? '▾' : '▸'}
            </button>
          )}
        </span>
        <span className="item-ico">⤷</span>
        <span className="step-name">
          <b>{item.key}</b>
          <span className="kind">child workflow run</span>
        </span>
        <span className="step-status">
          <Status status={st} />
        </span>
        <span className="step-dur" />
        <span className="step-badge" />
        <span className="step-extras">
          {a?.state === 'blocked' || a?.state === 'waiting' ? (
            <span className="step-wait">
              {a.waiting_on?.text ? `waiting for ${a.waiting_on.text}` : a.reason}
              {a.waiting_on?.link && <LinkIcon link={a.waiting_on.link} />}
            </span>
          ) : null}
        </span>
        <span className="step-actions" />
      </div>
      {item.child_id && expanded && <ChildSteps id={item.child_id} depth={depth} selected={selected} onSelect={onSelect} openChat={openChat} />}
    </>
  )
}

// ChildSteps loads a child workflow run, live, only while it is expanded.
function ChildSteps({ id, depth, selected, onSelect, openChat }: { id: string; depth: number; selected: Selection | null; onSelect: (s: Selection) => void; openChat: OpenChat }) {
  const { detail, error } = useWorkflowRun(id)
  if (!detail) return <div className="step loading" style={{ '--ind': (depth + 1) * 22 + 'px' } as React.CSSProperties}>{error || 'Loading…'}</div>
  return <Steps detail={detail} selected={selected} onSelect={onSelect} depth={depth + 1} openChat={openChat} />
}
