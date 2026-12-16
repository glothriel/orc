// The chat with one agent node of a workflow run, in a modal: a node has at
// most one chat, created by its first message and moved to the newest node run
// when a message is sent after a newer one exists.
import { type FormEvent, useEffect, useState } from 'react'
import { type ChatDetail, type ChatView, type SendChatResponse, enc, getJSON, postJSON } from './api'
import { subscribe } from './stream'
import { Status } from './components'
import { Transcript } from './Transcript'

// chat is the node's chat from the list of the workflow run, if it has one;
// the modal loads only its detail. After the first message creates the chat the
// modal keeps the returned chat_id, it does not wait for the list.
export function ChatModal({ run, node, chat: listed, onClose }: { run: string; node: string; chat?: ChatView; onClose: () => void }) {
  const [created, setCreated] = useState('')
  const chatId = created || listed?.id || ''
  const [chat, setChat] = useState<ChatDetail | null>(null)
  const [error, setError] = useState('')
  const [text, setText] = useState('')
  const [sending, setSending] = useState(false)

  useEffect(() => {
    const h = (e: KeyboardEvent) => e.key === 'Escape' && onClose()
    window.addEventListener('keydown', h)
    return () => window.removeEventListener('keydown', h)
  }, [onClose])

  useEffect(() => {
    if (!chatId) return
    const ctl = new AbortController()
    const load = () =>
      getJSON<ChatDetail>(`/api/chats/${enc(chatId)}`, ctl.signal)
        .then((c) => {
          setChat(c)
          setError('')
        })
        .catch((e: Error) => {
          if (!ctl.signal.aborted) setError(e.message)
        })
    const unsubscribe = subscribe(`chat:${chatId}`, {
      onOpen: load,
      onMessage: (m) => {
        if (m.event === 'chat') load()
      },
    })
    load()
    const timer = window.setInterval(load, 10000)
    return () => {
      ctl.abort()
      unsubscribe()
      window.clearInterval(timer)
    }
  }, [chatId])

  const answering = chat?.status === 'answering'
  const offline = !!chat && !chat.worker_connected
  const ended = !!chat && !chat.workflow_run_running
  const send = (e: FormEvent) => {
    e.preventDefault()
    if (!text.trim() || sending || answering || offline) return
    setSending(true)
    postJSON<SendChatResponse>(`/api/workflow-runs/${enc(run)}/chats`, { node, text })
      .then((r) => {
        setText('')
        setError('')
        setCreated(r.chat_id)
      })
      .catch((err: Error) => setError(err.message))
      .finally(() => setSending(false))
  }

  return (
    <div className="modal-backdrop" onClick={onClose}>
      <div className="modal chat-modal" role="dialog" aria-label={`Chat with ${node}`} onClick={(e) => e.stopPropagation()}>
        <header className="modal-head">
          <h2>
            Chat with <code>{node}</code>
            {chat && <span className="muted"> · node run #{chat.number}</span>}
          </h2>
          {chat && <Status status={chat.status} />}
          {chat && <span className="muted small">worker {chat.worker}</span>}
          <button className="modal-close" onClick={onClose} aria-label="Close">
            ×
          </button>
        </header>
        <div className="modal-body">
          {chatId && !chat && !error && <p className="muted">Loading…</p>}
          {chatId && !chat && error && <p className="error error-box">{error}</p>}
          {!chatId && (
            <div className="empty">
              <b>No chat with this agent yet</b>
              <p className="muted">
                The chat starts with your first message. It is a fork of the agent's session as of its newest node run, in a read-only
                snapshot; the workflow does not see it.
              </p>
            </div>
          )}
          {chat && (
            <>
              {chat.moves_to ? (
                <p className="notice">
                  Your next message moves this chat to node run <b>#{chat.moves_to}</b>: the agent will be told what was discussed here.
                </p>
              ) : null}
              <div className="chat-turns">
                {chat.items.map((t, i) => {
                  const mark = t.number && t.number !== chat.items[i - 1]?.number ? t.number : 0
                  return (
                    <section key={t.job_id} className="chat-turn">
                      {mark > 0 && <div className="turn-mark">node run #{mark}</div>}
                      <Transcript jobId={t.job_id} running={!t.finished_at || t.finished_at.startsWith('0001-')} />
                      {t.status === 'running' && <p className="muted small">answering…</p>}
                      {t.error && <p className="error">{t.error}</p>}
                    </section>
                  )
                })}
              </div>
            </>
          )}
        </div>
        {(chat || !chatId) && error && <p className="error error-box small">{error}</p>}
        {chatId && !chat ? null : ended ? (
          <p className="muted small modal-foot">The workflow run has ended: this chat is history, read-only.</p>
        ) : (
          <form className="chat-input modal-foot" onSubmit={send}>
            <textarea
              value={text}
              onChange={(e) => setText(e.target.value)}
              placeholder={offline ? `Worker ${chat!.worker} is offline: the chat lives there.` : answering ? 'The agent is answering…' : 'Ask the agent…'}
              disabled={offline}
              rows={3}
              onKeyDown={(e) => {
                if (e.key === 'Enter' && (e.metaKey || e.ctrlKey)) send(e)
              }}
            />
            <button type="submit" disabled={offline || answering || sending || !text.trim()}>
              Send
            </button>
          </form>
        )}
        {offline && !ended && <p className="error small modal-foot">Worker {chat!.worker} is offline: new messages cannot be sent.</p>}
      </div>
    </div>
  )
}
