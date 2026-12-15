// Runs ELK off the main thread: answers {id, graph} with {id, result} or
// {id, error}.
import ELK, { type ElkNode } from 'elkjs/lib/elk.bundled.js'

const elk = new ELK()

self.onmessage = (ev: MessageEvent<{ id: number; graph: ElkNode }>) => {
  const { id, graph } = ev.data
  elk.layout(graph).then(
    (result) => self.postMessage({ id, result }),
    (err: unknown) => self.postMessage({ id, error: err instanceof Error ? err.message : String(err) }),
  )
}
