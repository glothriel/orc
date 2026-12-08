// The Chats panel of a run: the chats of the run and its descendants, and the
// chats that can be started now, each with the step it belongs to.
import { chatPath } from '../router'
import { Link, Status } from '../components'
import { useChatTargets, useChats, useOpenChat } from '../useChats'
import type { Selection } from '../selection'

export function RunChats({ id, onSelect }: { id: string; onSelect: (s: Selection) => void }) {
  const { list, error } = useChats(id, { tree: true })
  const targets = useChatTargets(id)
  const opening = useOpenChat()
  if (list === null || targets === null) return <p className="muted">{error || 'Loading…'}</p>
  const startable = targets.filter((t) => !list.some((c) => c.workflow_run_id === t.workflow_run_id && c.node === t.node && c.number === t.number))
  if (list.length === 0 && startable.length === 0)
    return (
      <div className="empty">
        <b>No chats</b>
        <p className="muted">A chat can be started with an agent while its workflow run is running. No agent of this workflow run, or of its children, can chat now.</p>
      </div>
    )
  return (
    <div className="run-chats">
      {opening.error && <p className="error error-box small">Could not start the chat: {opening.error}</p>}
      {list.length > 0 && <h3>Chats ({list.length})</h3>}
      {list.map((c) => (
        <div key={c.id} className="chat-row">
          <div>
            <Link to={chatPath(c.id)}>{c.title || '(no message yet)'}</Link>
            <div className="small muted">
              <a href="#step" onClick={(e) => { e.preventDefault(); onSelect({ run: c.workflow_run_id, node: c.node }) }}>
                <code>{c.node}#{c.number}</code>
              </a>
              {c.workflow_run_id !== id && <> in a child workflow run</>} · {c.turns} messages · {c.created_by}
            </div>
          </div>
          <Status status={c.status} />
        </div>
      ))}
      {startable.length > 0 && <h3>Can be started now</h3>}
      {startable.map((t) => (
        <div key={`${t.workflow_run_id}/${t.node}#${t.number}`} className="chat-row">
          <div>
            <b>Agent <code>{t.node}#{t.number}</code></b>
            <div className="small muted">
              {t.workflow_run_id === id ? 'this workflow run' : <>child workflow run <b>{t.subject}</b></>}
            </div>
          </div>
          <button className="chat-btn" disabled={!!opening.busy} onClick={() => opening.open(t.workflow_run_id, t.node, t.number)}>
            {opening.busy === `${t.workflow_run_id}/${t.node}#${t.number}` ? 'Starting…' : '💬 Start chat'}
          </button>
        </div>
      ))}
    </div>
  )
}
