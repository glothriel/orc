// One side chat: every turn's transcript (the user's message, the agent's
// answer and tool calls, e.g. send_to_workflow) and a box for the next
// message. Live through /api/chats/{id}/stream.
import { type FormEvent, useEffect, useState } from 'react'
import { type ChatDetail, enc, getJSON, postJSON } from '../api'
import { formatTime } from '../time'
import { Link, Status } from '../components'
import { workflowRunPath } from '../router'
import { Transcript } from '../Transcript'

export function ChatPage({ id }: { id: string }) {
  const [chat, setChat] = useState<ChatDetail | null>(null)
  const [error, setError] = useState('')
  const [text, setText] = useState('')
  const [sending, setSending] = useState(false)

  useEffect(() => {
    const ctl = new AbortController()
    const load = () =>
      getJSON<ChatDetail>(`/api/chats/${enc(id)}`, ctl.signal)
        .then((c) => {
          setChat(c)
          setError('')
        })
        .catch((e: Error) => {
          if (!ctl.signal.aborted) setError(e.message)
        })
    const es = new EventSource(`/api/chats/${enc(id)}/stream`)
    es.onopen = load
    es.addEventListener('chat', load)
    load()
    // edge status and whether the workflow takes feedback change without
    // a chat event
    const timer = window.setInterval(load, 10000)
    return () => {
      ctl.abort()
      es.close()
      window.clearInterval(timer)
    }
  }, [id])

  if (error && !chat) return <main className="page error">{error}</main>
  if (!chat) return <main className="page muted">Loading…</main>

  const answering = chat.status === 'answering'
  const disabled = !chat.edge_connected || answering || sending
  const send = (e: FormEvent) => {
    e.preventDefault()
    if (!text.trim() || disabled) return
    setSending(true)
    postJSON<{ job_id: string }>(`/api/chats/${enc(id)}/messages`, { text })
      .then(() => {
        setText('')
        setError('')
        return getJSON<ChatDetail>(`/api/chats/${enc(id)}`).then(setChat)
      })
      .catch((err: Error) => setError(err.message))
      .finally(() => setSending(false))
  }

  return (
    <main className="page chat">
      <header className="chat-head">
        <h1>Chat with {chat.node}#{chat.number}</h1>
        <Status status={chat.status} />
        <span className="muted">
          <Link to={workflowRunPath(chat.workflow_run_id)}>{chat.workflow_run_id}</Link> · {chat.repos.join(', ')} · edge {chat.edge} ·
          opened by {chat.created_by} {formatTime(chat.created_at)}
        </span>
        <span className={'badge ' + (chat.accepts_feedback ? 'on' : 'off')}
          title="whether the agent can send feedback to the workflow now (send_to_workflow)">
          {chat.accepts_feedback ? 'workflow takes feedback' : 'workflow takes no feedback now'}
        </span>
      </header>
      <p className="muted small">
        A fork of the agent's session as of this run, in a read-only snapshot of its repositories: the workflow
        does not see this chat. Ask the agent to send something to the workflow; it confirms the text with you first.
      </p>
      <div className="chat-turns">
        {chat.items.length === 0 && <p className="muted">No messages yet.</p>}
        {chat.items.map((t) => (
          <section key={t.job_id} className="chat-turn">
            <Transcript jobId={t.job_id} title="" bare />
            {t.status === 'running' && <p className="muted small">answering…</p>}
            {t.error && <p className="error">{t.error}</p>}
          </section>
        ))}
      </div>
      {error && <p className="error">{error}</p>}
      {!chat.workflow_run_running ? (
        <p className="muted">The workflowRun has ended: chats are only on running workflowRuns, this one is history.</p>
      ) : (
        <>
          <form className="chat-input" onSubmit={send}>
            <textarea
              value={text}
              onChange={(e) => setText(e.target.value)}
              placeholder={
                !chat.edge_connected
                  ? `Edge ${chat.edge} is offline: the chat lives there.`
                  : answering
                    ? 'The agent is answering…'
                    : 'Ask the agent…'
              }
              disabled={!chat.edge_connected}
              rows={3}
              onKeyDown={(e) => {
                if (e.key === 'Enter' && (e.metaKey || e.ctrlKey)) send(e)
              }}
            />
            <button type="submit" disabled={disabled || !text.trim()}>
              Send
            </button>
          </form>
          {!chat.edge_connected && <p className="error small">Edge {chat.edge} is offline: new messages cannot be sent.</p>}
        </>
      )}
    </main>
  )
}
