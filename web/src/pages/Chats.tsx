// Side chats: every chat (newest change first), live.
import type { ChatView } from '../api'
import { formatTime } from '../time'
import { Link, Status } from '../components'
import { chatPath, instancePath } from '../router'
import { useChats } from '../useChats'

export function ChatTable({ list, showInstance }: { list: ChatView[]; showInstance: boolean }) {
  return (
    <table>
      <thead>
        <tr>
          <th>Chat</th>
          {showInstance && <th>Instance</th>}
          <th>Run</th>
          <th>Status</th>
          <th>Messages</th>
          <th>By</th>
          <th>Last change</th>
        </tr>
      </thead>
      <tbody>
        {list.map((c) => (
          <tr key={c.id}>
            <td>
              <Link to={chatPath(c.id)}>{c.title || '(no message yet)'}</Link>
            </td>
            {showInstance && (
              <td>
                <Link to={instancePath(c.instance_id)}>{c.instance_id}</Link>
              </td>
            )}
            <td>
              {c.node}#{c.visit}
            </td>
            <td>
              <Status status={c.status} />
            </td>
            <td>{c.turns}</td>
            <td>{c.created_by}</td>
            <td>{formatTime(c.updated_at)}</td>
          </tr>
        ))}
      </tbody>
    </table>
  )
}

export function ChatsPage() {
  const { list, error } = useChats()
  return (
    <main className="page">
      <div className="toolbar">
        <h1>Chats</h1>
      </div>
      {error && <p className="error">{error}</p>}
      {list === null ? (
        <p className="muted">Loading…</p>
      ) : list.length === 0 ? (
        <p className="muted">No chats. Open one from an agent run of an instance (node panel, “Chat”).</p>
      ) : (
        <ChatTable list={list} showInstance />
      )}
    </main>
  )
}
