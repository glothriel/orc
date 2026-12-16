// Chats of one workflow run, or all, reloaded on every chat change
// (topic `chats`).
import { createContext, useEffect, useState } from 'react'
import { subscribe } from './stream'
import { type ChatView, enc, getJSON } from './api'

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
    const unsubscribe = subscribe('chats', {
      onOpen: load,
      onMessage: (m) => {
        if (m.event !== 'chat') return
        const c = m.data as ChatView
        if (!workflowRunId || tree || c.workflow_run_id === workflowRunId) load()
      },
    })
    load()
    return () => {
      ctl.abort()
      unsubscribe()
    }
  }, [workflowRunId, tree])
  return { list, error }
}


// OpenChat opens the chat modal of a node of a workflow run (run is the ID of
// the workflow run the node belongs to, a child's or the page's own).
export type OpenChat = (run: string, node: string) => void

// chatFor finds the chat of a node of a workflow run in the list of the tree.
export function chatFor(list: ChatView[] | null, run: string, node: string): ChatView | undefined {
  return (list ?? []).find((c) => c.workflow_run_id === run && c.node === node)
}

// ChatsContext carries the chat list of the page to the rows and the node detail.
export const ChatsContext = createContext<ChatView[] | null>(null)
