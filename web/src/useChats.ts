// Chats of one instance, or all, reloaded on every chat change
// (/api/chats/stream).
import { useEffect, useState } from 'react'
import { type ChatView, enc, getJSON } from './api'

export function useChats(instanceId?: string): { list: ChatView[] | null; error: string } {
  const [list, setList] = useState<ChatView[] | null>(null)
  const [error, setError] = useState('')
  useEffect(() => {
    const ctl = new AbortController()
    const path = instanceId ? `/api/instances/${enc(instanceId)}/chats` : '/api/chats'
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
      if (!instanceId || c.instance_id === instanceId) load()
    })
    load()
    return () => {
      ctl.abort()
      es.close()
    }
  }, [instanceId])
  return { list, error }
}

