// One live stream of a job's events, shared by the transcript and the setup block.
import { useEffect, useState } from 'react'
import { type JobEvent, enc } from './api.ts'

export type JobStream = { events: JobEvent[]; live: boolean }

// useJobEvents subscribes to the events of a job: the server replays stored
// events first, then streams live ones; a reconnect resumes after
// Last-Event-ID. A null job id opens no stream.
export function useJobEvents(jobId: string | null): JobStream {
  const [state, setState] = useState<{ jobId: string | null; events: JobEvent[]; live: boolean }>({ jobId, events: [], live: false })

  useEffect(() => {
    if (!jobId) return
    const es = new EventSource(`/api/jobs/${enc(jobId)}/stream`)
    es.onopen = () => setState((s) => (s.jobId === jobId ? { ...s, live: true } : { jobId, events: [], live: true }))
    es.onerror = () => setState((s) => (s.jobId === jobId ? { ...s, live: false } : s))
    es.addEventListener('job_event', (ev) => {
      const e = JSON.parse((ev as MessageEvent<string>).data) as JobEvent
      setState((s) => {
        const events = s.jobId === jobId ? s.events : []
        return events.some((x) => x.seq === e.seq) ? s : { jobId, events: [...events, e], live: s.jobId === jobId && s.live }
      })
    })
    return () => es.close()
  }, [jobId])

  // the events of a previous job are never shown for the current one
  return state.jobId === jobId ? { events: state.events, live: state.live } : { events: [], live: false }
}

export type Grant = { egress: Record<string, unknown>; capabilities: string[] }

// grantOf extracts the last grant event: the effective egress and capabilities of the job.
export function grantOf(events: JobEvent[]): Grant | undefined {
  for (let i = events.length - 1; i >= 0; i--) {
    if (events[i].kind !== 'grant') continue
    const d = (events[i].data && typeof events[i].data === 'object' ? events[i].data : {}) as { egress?: unknown; capabilities?: unknown }
    const eg = d.egress && typeof d.egress === 'object' && !Array.isArray(d.egress) ? (d.egress as Record<string, unknown>) : {}
    return { egress: eg, capabilities: Array.isArray(d.capabilities) ? d.capabilities.filter((c): c is string => typeof c === 'string') : [] }
  }
  return undefined
}
