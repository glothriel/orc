// The mock backend of the dev server: replaces window.fetch and
// window.EventSource with answers of route(). Loaded only by main.tsx in dev.
import { jobEvents } from './data.ts'
import { parseScenarios, route, streamReplay } from './routes.ts'

const scenarios = parseScenarios(new URLSearchParams(window.location.search).get('scenario'))
const realFetch = window.fetch.bind(window)

window.fetch = (input, init) => {
  const url = new URL(typeof input === 'string' || input instanceof URL ? String(input) : input.url, window.location.href)
  // only the API is mocked: the dev server's own modules load as usual
  if (!url.pathname.startsWith('/api/')) return realFetch(input, init)
  const method = (init?.method ?? (input instanceof Request ? input.method : 'GET')).toUpperCase()
  let body: unknown
  try {
    body = typeof init?.body === 'string' ? JSON.parse(init.body) : undefined
  } catch {
    body = undefined
  }
  const reply = route(method, url.pathname, url.search, scenarios, body)
  if (reply === 'pending')
    return new Promise<Response>((_, reject) => {
      init?.signal?.addEventListener('abort', () => reject(new DOMException('aborted', 'AbortError')))
    })
  return Promise.resolve(
    new Response(JSON.stringify(reply.body), {
      status: reply.status,
      statusText: reply.status === 200 ? 'OK' : 'Mock',
      headers: { 'Content-Type': 'application/json' },
    }),
  )
}

// FakeES opens and stays quiet; /api/stream replays the events of its job: topics; the old job stream (still used by the transcript) its job.
class FakeES extends EventTarget {
  static readonly CONNECTING = 0
  static readonly OPEN = 1
  static readonly CLOSED = 2
  readonly CONNECTING = 0
  readonly OPEN = 1
  readonly CLOSED = 2
  readyState = 0
  onopen: ((ev: Event) => void) | null = null
  onerror: ((ev: Event) => void) | null = null
  onmessage: ((ev: MessageEvent) => void) | null = null
  readonly url: string
  readonly withCredentials = false
  private timer: number

  constructor(url: string | URL) {
    super()
    this.url = String(url)
    this.timer = window.setTimeout(() => {
      this.readyState = 1
      const open = new Event('open')
      this.onopen?.(open)
      this.dispatchEvent(open)
      const job = /^\/api\/jobs\/([^/]+)\/stream/.exec(new URL(this.url, window.location.href).pathname)
      const u = new URL(this.url, window.location.href)
      if (u.pathname === '/api/stream') for (const m of streamReplay(u.search)) this.dispatchEvent(new MessageEvent('message', { data: JSON.stringify(m) }))
      if (job) for (const e of jobEvents(decodeURIComponent(job[1]))) this.dispatchEvent(new MessageEvent('job_event', { data: JSON.stringify(e) }))
    }, 0)
  }

  close() {
    this.readyState = 2
    window.clearTimeout(this.timer)
  }
}

window.EventSource = FakeES as unknown as typeof EventSource
