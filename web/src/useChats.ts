// Chats of one workflow run, or all, reloaded on every chat change
// (/api/chats/stream).
import { useEffect, useState } from 'react'
import { type ChatTarget, type ChatView, enc, getJSON, postJSON } from './api'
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
// busy is the key of the node run being started.
export function useOpenChat(): { open: (runId: string, node: string, number: number) => void; error: string; busy: string } {
  const [error, setError] = useState('')
  const [busy, setBusy] = useState('')
  const open = (runId: string, node: string, number: number) => {
    setError('')
    setBusy(`${runId}/${node}#${number}`)
    postJSON<ChatView>(`/api/workflow-runs/${enc(runId)}/chats`, { node, number })
      .then((c) => navigate(chatPath(c.id)))
      .catch((e: Error) => setError(e.message))
      .finally(() => setBusy(''))
  }
  return { open, error, busy }
}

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
