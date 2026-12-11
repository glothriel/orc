// Chats of one workflow run, or all, reloaded on every chat change
// (/api/chats/stream).
import { useEffect, useState } from 'react'
import { type ChatTarget, type ChatView, enc, getJSON } from './api'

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


// OpenChat opens the chat modal of a node of a workflow run (run is the ID of
// the workflow run the node belongs to, a child's or the page's own).
export type OpenChat = (run: string, node: string) => void

// useChatTargets lists the node runs a chat can be started on now in the tree
// of a workflow run, reloaded on every chat change.
export function useChatTargets(workflowRunId: string): ChatTarget[] | null {
  const [list, setList] = useState<ChatTarget[] | null>(null)
  useEffect(() => {
    const ctl = new AbortController()
    const load = () =>
      getJSON<ChatTarget[]>(`/api/workflow-runs/${enc(workflowRunId)}/chat-targets`, ctl.signal)
        .then(setList)
        .catch(() => {})
    const es = new EventSource('/api/chats/stream')
    es.addEventListener('chat', load)
    load()
    return () => {
      ctl.abort()
      es.close()
    }
  }, [workflowRunId])
  return list
}
