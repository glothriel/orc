// One EventSource per page: components subscribe by topic and the manager keeps
// a single /api/stream connection for the union of the topics. The topic set is
// fixed per connection, so a change reconnects (debounced to one tick, so
// components that mount together open one connection) and every (re)open calls
// onOpen of every subscriber, which reloads its snapshot.

export type StreamMessage = { topic: string; event: string; id?: string; data: unknown }

export type Subscriber = {
  onMessage: (m: StreamMessage) => void
  onOpen?: () => void
  onError?: () => void
  // the seq of the last event the subscriber holds, for a job: topic
  after?: () => number
}

const subs = new Map<string, Set<Subscriber>>()
let es: EventSource | null = null
let openTopics = ''
let timer: ReturnType<typeof setTimeout> | null = null

function topicKey(): string {
  return [...subs.keys()].sort().join('\n')
}

export function streamURL(): string {
  const q = new URLSearchParams()
  for (const topic of [...subs.keys()].sort()) q.append('topic', topic)
  for (const [topic, set] of subs) {
    if (!topic.startsWith('job:')) continue
    let seq = 0
    for (const s of set) seq = Math.max(seq, s.after?.() ?? 0)
    if (seq > 0) q.append('after', `${topic.slice('job:'.length)}:${seq}`)
  }
  return `/api/stream?${q}`
}

function all(f: (s: Subscriber) => void) {
  for (const set of [...subs.values()]) for (const s of [...set]) f(s)
}

function sync() {
  timer = null
  const key = topicKey()
  if (subs.size === 0) {
    es?.close()
    es = null
    openTopics = ''
    return
  }
  if (es && key === openTopics) return
  es?.close()
  openTopics = key
  const conn = new EventSource(streamURL())
  es = conn
  conn.onopen = () => {
    if (es === conn) all((s) => s.onOpen?.())
  }
  conn.onerror = () => {
    if (es === conn) all((s) => s.onError?.())
  }
  conn.addEventListener('message', (ev) => {
    if (es !== conn) return
    let m: StreamMessage
    try {
      m = JSON.parse((ev as MessageEvent<string>).data) as StreamMessage
    } catch {
      return
    }
    for (const s of [...(subs.get(m.topic) ?? [])]) s.onMessage(m)
  })
}

function schedule() {
  if (timer === null) timer = setTimeout(sync, 0)
}

// subscribe adds a subscriber to a topic and returns its unsubscribe.
export function subscribe(topic: string, sub: Subscriber): () => void {
  let set = subs.get(topic)
  if (!set) subs.set(topic, (set = new Set()))
  set.add(sub)
  schedule()
  return () => {
    const cur = subs.get(topic)
    if (!cur?.delete(sub)) return
    if (cur.size === 0) subs.delete(topic)
    schedule()
  }
}
