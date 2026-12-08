// Chats of one workflow run, or all, reloaded on every chat change
// (/api/chats/stream).
import { useEffect, useState } from 'react'
import { type ChatView, enc, getJSON, postJSON } from './api'
import { chatPath, navigate } from './router'

export function useChats(workflowRunId?: string, opts: { tree?: boolean } = {}): { list: ChatView[] | null; error: string } {
  const [list, setList] = useState<ChatView[] | null>(null)
  const [error, setError] = useState('')
  const tree = !!opts.tree
  useEffect(() => {
    const ctl = new AbortController()
    const path = workflowRunId ? `/api/workflow-runs/${enc(workflowRunId)}/chats${tree ? '?tree=1' : ''}` : '/api/chats'
    const load = () =>
      getJSON<ChatView[]>(path, ctl.signal)
        .then((l) => {
          setList(l)
          setError('')
        })
        .catch((e: Error) => {
          if (!ctl.signal.aborted) setError(e.message)
        })
    const es = new EventSource('/api/chats/stream')
    es.onopen = load
    es.addEventListener('chat', (ev) => {
      const c = JSON.parse((ev as MessageEvent<string>).data) as ChatView
      if (!workflowRunId || tree || c.workflow_run_id === workflowRunId) load()
    })
    load()
    return () => {
      ctl.abort()
      es.close()
    }
  }, [workflowRunId, tree])
  return { list, error }
}


// useOpenChat starts (or opens) a chat for a node run of a workflow run and goes to it.
export function useOpenChat(): { open: (runId: string, node: string, number: number) => void; error: string } {
  const [error, setError] = useState('')
  const open = (runId: string, node: string, number: number) => {
    setError('')
    postJSON<ChatView>(`/api/workflow-runs/${enc(runId)}/chats`, { node, number })
      .then((c) => navigate(chatPath(c.id)))
      .catch((e: Error) => setError(e.message))
  }
  return { open, error }
}
