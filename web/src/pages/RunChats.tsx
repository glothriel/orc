// The Chats panel of a workflow run: one row per agent node of the run and its
// child workflow runs. Nodes with a chat come first, then "Start chat".
import { Status } from '../components'
import { type OpenChat, useChatTargets, useChats } from '../useChats'
import type { Selection } from '../selection'

export function RunChats({ id, onSelect, openChat }: { id: string; onSelect: (s: Selection) => void; openChat: OpenChat }) {
  const { list, error } = useChats(id, { tree: true })
  const targets = useChatTargets(id)
  if (error && list === null) return <p className="error error-box">Could not load the chats: {error}</p>
  if (list === null || targets === null) return <p className="muted">Loading…</p>
  const withChat = [...list].sort((a, b) => b.updated_at.localeCompare(a.updated_at))
  const without = targets.filter((t) => !list.some((c) => c.workflow_run_id === t.workflow_run_id && c.node === t.node))
  if (withChat.length === 0 && without.length === 0)
    return (
      <div className="empty">
        <b>Nothing to chat with</b>
        <p className="muted">A chat can be started with an agent while its workflow run is running. No agent of this workflow run, or of its children, can chat now.</p>
      </div>
    )
  const newer = (c: { workflow_run_id: string; node: string; number: number }) =>
    targets.find((t) => t.workflow_run_id === c.workflow_run_id && t.node === c.node && t.number > c.number)?.number
  return (
    <div className="run-chats">
      {withChat.length > 0 && <h3>Chats ({withChat.length})</h3>}
      {withChat.map((c) => {
        const n = newer(c)
        return (
          <div key={c.id} className="chat-row clickable" onClick={() => openChat(c.workflow_run_id, c.node)}>
            <div>
              <b className="chat-title">{c.title}</b>
              <div className="small muted">
                <a href="#step" onClick={(e) => { e.stopPropagation(); e.preventDefault(); onSelect({ run: c.workflow_run_id, node: c.node }) }}>
                  <code>{c.node}</code>
                </a>
                {c.workflow_run_id !== id && <> in a child workflow run</>} · {c.turns} {c.turns === 1 ? 'message' : 'messages'}
                {n && <span className="behind"> · Newer node run #{n}</span>}
              </div>
            </div>
            <Status status={c.status} />
          </div>
        )
      })}
      {without.length > 0 && <h3>No chat yet</h3>}
      {without.map((t) => (
        <div key={`${t.workflow_run_id}/${t.node}`} className="chat-row">
          <div>
            <b>Agent <code>{t.node}</code></b>
            <div className="small muted">{t.workflow_run_id === id ? 'this workflow run' : <>child workflow run <b>{t.subject}</b></>}</div>
          </div>
          <button className="chat-btn" onClick={() => openChat(t.workflow_run_id, t.node)}>💬 Start chat</button>
        </div>
      ))}
    </div>
  )
}
