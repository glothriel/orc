// Side chats: every chat (newest change first), live.
import type { ChatView } from '../api'
import { formatTime } from '../time'
import { Link, Status } from '../components'
import { chatPath, workflowRunPath } from '../router'
import { useChats } from '../useChats'

export function ChatTable({ list, showWorkflowRun }: { list: ChatView[]; showWorkflowRun: boolean }) {
  return (
    <table>
      <thead>
        <tr>
          <th>Chat</th>
          {showWorkflowRun && <th>Workflow run</th>}
          <th>Node run</th>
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
            {showWorkflowRun && (
              <td>
                <Link to={workflowRunPath(c.workflow_run_id)}>{c.workflow_run_id}</Link>
              </td>
            )}
            <td>
              {c.node}#{c.number}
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
        <p className="muted">No chats. Open one from a node run of an agent node in a workflow run (node panel, “Chat”).</p>
      ) : (
        <ChatTable list={list} showWorkflowRun />
      )}
    </main>
  )
}
