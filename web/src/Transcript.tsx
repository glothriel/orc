// Live transcript of a job: agent messages as text, tool calls as
// collapsible rows, permission events, shell output.
import { useEffect, useState } from 'react'
import { type JobEvent, enc } from './api'
import { JSONView } from './components'

type Obj = Record<string, unknown>

const obj = (v: unknown): Obj => (v && typeof v === 'object' ? (v as Obj) : {})
const str = (v: unknown): string => (typeof v === 'string' ? v : '')

// text extracts the text of an ACP content block (or a list of them).
function text(v: unknown): string {
  if (Array.isArray(v)) return v.map(text).join('')
  const o = obj(v)
  if (typeof o.text === 'string') return o.text
  if (o.content !== undefined) return text(o.content)
  return ''
}

type Entry =
  | { kind: 'message'; text: string }
  | { kind: 'tool'; id: string; title: string; status: string; tool: Obj; updates: Obj[] }
  | { kind: 'permission'; tool: string; option: string }
  | { kind: 'shell'; output: string; exitCode: unknown }
  | { kind: 'grant'; egress: Record<string, Obj>; capabilities: string[] }
  | { kind: 'note'; text: string }
  | { kind: 'sandbox'; text: string }
  | { kind: 'user'; text: string }
  | { kind: 'other'; event: JobEvent }

// sandboxLabel names what a job waits for: a free slot of the pool or the
// sandbox waking up.
function sandboxLabel(state: string): string {
  return state === 'waiting' ? 'waiting for a sandbox' : state === 'waking' ? 'waking sandbox' : 'sandbox ' + state
}

// entries folds job events into transcript entries: consecutive message
// chunks join, tool call updates attach to their tool call.
function entries(events: JobEvent[]): Entry[] {
  const out: Entry[] = []
  const tools = new Map<string, Extract<Entry, { kind: 'tool' }>>()
  for (const ev of events) {
    const d = obj(ev.data)
    switch (ev.kind) {
      case 'agent_message': {
        const t = text(d.content)
        const prev = out[out.length - 1]
        if (prev?.kind === 'message') prev.text += t
        else out.push({ kind: 'message', text: t })
        break
      }
      case 'tool_call': {
        const id = str(d.toolCallId) || String(ev.seq)
        const e = { kind: 'tool' as const, id, title: str(d.title) || id, status: str(d.status), tool: d, updates: [] }
        tools.set(id, e)
        out.push(e)
        break
      }
      case 'tool_call_update': {
        const t = tools.get(str(d.toolCallId))
        if (t) {
          t.updates.push(d)
          if (str(d.status)) t.status = str(d.status)
          if (str(d.title)) t.title = str(d.title)
        } else out.push({ kind: 'other', event: ev })
        break
      }
      case 'permission':
        out.push({ kind: 'permission', tool: str(d.tool), option: str(d.option) })
        break
      case 'grant': {
        const eg = obj(d.egress)
        out.push({ kind: 'grant', egress: Object.fromEntries(Object.entries(eg).map(([k, v]) => [k, obj(v)])), capabilities: Array.isArray(d.capabilities) ? d.capabilities.map(str) : [] })
        break
      }
      case 'shell_output':
        out.push({ kind: 'shell', output: str(d.output), exitCode: d.exit_code })
        break
      case 'reminder':
        out.push({ kind: 'note', text: 'reminder sent: ' + str(d.text) })
        break
      case 'user_message':
        out.push({ kind: 'user', text: str(d.text) })
        break
      case 'sandbox':
        out.push({ kind: 'sandbox', text: sandboxLabel(str(d.state)) })
        break
      case 'snapshot_error':
        out.push({ kind: 'note', text: 'no chat snapshot: ' + str(d.error) })
        break
      default:
        out.push({ kind: 'other', event: ev })
    }
  }
  // a sandbox state is shown only while nothing follows it: once the agent
  // runs (or anything else happens) the wait is over
  const last = out.length - 1
  return out.filter((e, i) => e.kind !== 'sandbox' || (i === last))
}

export function Transcript({ jobId, title, bare }: { jobId: string; title: string; bare?: boolean }) {
  const [events, setEvents] = useState<JobEvent[]>([])
  const [live, setLive] = useState(false)

  useEffect(() => {
    // the server replays stored events first, then streams live ones;
    // a reconnect resumes after Last-Event-ID
    const es = new EventSource(`/api/jobs/${enc(jobId)}/stream`)
    es.onopen = () => setLive(true)
    es.onerror = () => setLive(false)
    es.addEventListener('job_event', (ev) => {
      const e = JSON.parse((ev as MessageEvent<string>).data) as JobEvent
      setEvents((list) => (list.some((x) => x.seq === e.seq) ? list : [...list, e]))
    })
    return () => es.close()
  }, [jobId])

  // nodes that run no job (script, map, end, ...) have no events: hide
  if (events.length === 0) return null
  const list = entries(events)
  return (
    <div className="transcript">
      {!bare && (
        <>
          <h3>{title}</h3>
          <div className="muted small">
            job {jobId} · {events.length} events {live ? '· live' : ''}
          </div>
        </>
      )}
      {list.map((e, i) => {
        switch (e.kind) {
          case 'message':
            return (
              <div key={i} className="t-message">
                {e.text}
              </div>
            )
          case 'tool':
            return (
              <details key={i} className="t-tool">
                <summary>
                  <span className="t-tag">tool</span> {e.title} <span className="muted">{e.status}</span>
                </summary>
                <JSONView value={e.updates.length ? { call: e.tool, updates: e.updates } : e.tool} />
              </details>
            )
          case 'permission':
            return (
              <div key={i} className="t-permission">
                <span className="t-tag">permission</span> {e.tool} → {e.option || 'cancelled'}
              </div>
            )
          case 'grant': {
            const names = Object.keys(e.egress)
            return (
              <div key={i} className="t-grant">
                <span className="t-tag">grant</span>{' '}
                {names.length === 0 && <span className="muted">no egress</span>}
                {names.map((n) => (
                  <span key={n} className="t-egress">
                    <b>{n}</b>
                    {Object.keys(e.egress[n]).length > 0 && <code>{JSON.stringify(e.egress[n])}</code>}
                  </span>
                ))}
                {e.capabilities.length > 0 && (
                  <div className="small">
                    <span className="muted">capabilities</span>{' '}
                    {e.capabilities.map((c) => (
                      <span key={c} className="t-tag">
                        {c}
                      </span>
                    ))}
                  </div>
                )}
              </div>
            )
          }
          case 'shell':
            return (
              <div key={i} className="t-shell">
                <span className="t-tag">shell</span> exit code {String(e.exitCode)}
                <pre>{e.output}</pre>
              </div>
            )
          case 'user':
            return (
              <div key={i} className="t-user">
                {e.text}
              </div>
            )
          case 'sandbox':
            return (
              <div key={i} className="t-note muted">
                {e.text}…
              </div>
            )
          case 'note':
            return (
              <div key={i} className="t-note muted">
                {e.text}
              </div>
            )
          case 'other':
            return (
              <details key={i} className="t-tool">
                <summary>
                  <span className="t-tag">{e.event.kind}</span>
                </summary>
                <JSONView value={e.event.data} />
              </details>
            )
        }
      })}
    </div>
  )
}
