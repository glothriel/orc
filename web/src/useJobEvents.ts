// The events of a job, shared by the transcript and the setup block. A running
// job subscribes to job:<id> on the shared stream; an ended job is fetched once.
import { useEffect, useRef, useState } from 'react'
import { type JobEvent, enc, getJSON } from './api.ts'
import { subscribe } from './stream.ts'

export type JobStream = { events: JobEvent[]; live: boolean }

const lastSeq = (events: JobEvent[]) => events.reduce((n, e) => Math.max(n, e.seq), 0)

// JobHold holds the events of one job across the changes of its running state.
// follow(running) starts the source for that state and returns its stop: a
// running job subscribes to job:<id> with the last seq held as `after`, so a
// reconnect caused by any topic resumes without duplicates; an ended job holds
// no topic and fetches the events after the last seq held once.
export class JobHold {
  events: JobEvent[] = []
  live = false
  jobId: string
  private changed: () => void
  constructor(jobId: string, changed: () => void) {
    this.jobId = jobId
    this.changed = changed
  }

  private add(incoming: JobEvent[]) {
    const have = new Set(this.events.map((e) => e.seq))
    const fresh = incoming.filter((e) => !have.has(e.seq))
    if (fresh.length === 0) return
    this.events = [...this.events, ...fresh].sort((x, y) => x.seq - y.seq)
    this.changed()
  }

  private setLive(live: boolean) {
    if (this.live === live) return
    this.live = live
    this.changed()
  }

  follow(running: boolean): () => void {
    if (running) {
      const un = subscribe(`job:${this.jobId}`, {
        after: () => lastSeq(this.events),
        onOpen: () => this.setLive(true),
        onError: () => this.setLive(false),
        onMessage: (m) => this.add([m.data as JobEvent]),
      })
      return un
    }
    this.setLive(false)
    const ctl = new AbortController()
    getJSON<JobEvent[]>(`/api/jobs/${enc(this.jobId)}/events?after=${lastSeq(this.events)}`, ctl.signal)
      .then((evs) => this.add(evs))
      .catch(() => {})
    return () => ctl.abort()
  }
}

// useJobEvents holds the events of a job: subscribed while it runs (running,
// default true), fetched once when it has ended. live is true while the
// connection is open. A null job id holds nothing.
export function useJobEvents(jobId: string | null, running = true): JobStream {
  const [state, setState] = useState<{ jobId: string | null; events: JobEvent[]; live: boolean }>({ jobId, events: [], live: false })

  // the hold lives as long as the job id, so a job turning from running to ended keeps its events
  const hold = useRef<JobHold | null>(null)

  useEffect(() => {
    if (!jobId) return
    const h = new JobHold(jobId, () => setState({ jobId, events: h.events, live: h.live }))
    hold.current = h
  }, [jobId])

  useEffect(() => {
    if (!jobId || hold.current?.jobId !== jobId) return
    return hold.current.follow(running)
  }, [jobId, running])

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
