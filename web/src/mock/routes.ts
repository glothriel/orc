// The mock API as a pure function of the request: no window, no network.
import {
  chatViews,
  chats,
  jobEvents,
  workerInfos,
  jobWorkspace,
  runDetail,
  runExists,
  runTree,
} from './data.ts'

export type Reply = { status: number; body: unknown }
export type Scenario = 'loading' | 'empty' | 'error' | 'nochats' | 'nometa' | 'shrink' | 'offline' | 'ended' | 'chaterror' | 'title' | 'branded' | 'badicon'

const known: Scenario[] = ['loading', 'empty', 'error', 'nochats', 'nometa', 'shrink', 'offline', 'ended', 'chaterror', 'title', 'branded', 'badicon']

// parseScenarios reads the comma separated value of ?scenario=; unknown names are ignored.
export function parseScenarios(value: string | null): Set<Scenario> {
  return new Set((value ?? '').split(',').map((s) => s.trim()).filter((s): s is Scenario => known.includes(s as Scenario)))
}

const brandedIcon =
  'data:image/svg+xml,' +
  encodeURIComponent('<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><rect width="24" height="24" rx="6" fill="#2563eb"/><path d="M6 17l6-10 6 10z" fill="#fff"/></svg>')

const ok = (body: unknown): Reply => ({ status: 200, body })
const fail = (status: number, error: string): Reply => ({ status, body: { error } })

// shape names the endpoint of a path: ids are replaced by {id}.
function shape(seg: string[]): string {
  if ((seg[0] === 'workflow-runs' || seg[0] === 'chats' || seg[0] === 'jobs') && seg.length > 1) return [seg[0], '{id}', ...seg.slice(2)].join('/')
  return seg.join('/')
}

// streamReplay is what /api/stream sends when it opens: the stored events of
// each job: topic after its `after=<job>:<seq>` (split at the last colon).
export function streamReplay(search: string): { topic: string; event: string; data: unknown }[] {
  const q = new URLSearchParams(search)
  const after = new Map<string, number>()
  for (const a of q.getAll('after')) {
    const i = a.lastIndexOf(':')
    if (i >= 0) after.set(a.slice(0, i), Number(a.slice(i + 1)) || 0)
  }
  return q
    .getAll('topic')
    .filter((t) => t.startsWith('job:'))
    .flatMap((topic) => jobEvents(topic.slice('job:'.length)).filter((e) => e.seq > (after.get(topic.slice('job:'.length)) ?? 0)).map((e) => ({ topic, event: 'job_event', data: e })))
}

// route answers a request, or 'pending' when it never answers (scenario loading).
export function route(method: string, path: string, search: string, scenarios: Set<Scenario>, body?: unknown): Reply | 'pending' {
  const q = new URLSearchParams(search)
  const seg = path.replace(/^\/api\//, '').split('/').map(decodeURIComponent)
  const unmocked = fail(501, `not mocked: ${method} ${path}`)
  if (!path.startsWith('/api/')) return unmocked
  const key = `${method} ${shape(seg)}`

  switch (key) {
    case 'GET ui':
      // the mock only replaces fetch, so a served icon cannot load: branded uses a data URI, badicon the unmocked path
      if (scenarios.has('branded')) return ok({ title: 'Acme Automation', icon: brandedIcon })
      if (scenarios.has('badicon')) return ok({ title: 'Acme Automation', icon: '/api/ui/icon' })
      if (scenarios.has('title')) return ok({ title: 'Acme Automation', icon: '' })
      return ok({ title: 'orc', icon: '' })
    case 'GET workflow-runs':
      if (scenarios.has('loading')) return 'pending'
      if (scenarios.has('error')) return fail(500, 'database is locked')
      if (scenarios.has('empty')) return ok({ items: [], total: 0 })
      {
        const page = Number(q.get('page') ?? 1)
        const size = Number(q.get('size') ?? 15)
        if (!Number.isInteger(page) || page < 1) return fail(400, 'bad page')
        if (!Number.isInteger(size) || size < 1 || size > 100) return fail(400, 'bad size')
        let roots = runTree(q.get('archived') === '1')
        // shrink: the list has only 20 roots by the time a page past them is asked for
        if (scenarios.has('shrink') && page > 2) roots = roots.slice(0, 20)
        return ok({ items: roots.slice((page - 1) * size, page * size), total: roots.length })
      }
    case 'GET jobs/{id}/events': {
      const after = Number(q.get('after') ?? 0)
      return ok(jobEvents(seg[1]).filter((e) => e.seq > after))
    }
    case 'GET jobs/{id}/workspace': {
      const w = jobWorkspace(seg[1])
      return w ? ok(w) : fail(404, `job ${seg[1]} not found`)
    }
    case 'GET workflow-runs/{id}': {
      const d = runDetail(seg[1])
      return d ? ok(d) : fail(404, `workflow run ${seg[1]} not found`)
    }
    case 'GET workflow-runs/{id}/chats': {
      if (!runExists(seg[1])) return fail(404, `workflow run ${seg[1]} not found`)
      if (scenarios.has('loading')) return 'pending'
      if (scenarios.has('error')) return fail(500, 'database is locked')
      if (scenarios.has('nochats')) return ok([])
      const tree = q.get('tree') === '1'
      return ok(chatViews().filter((c) => tree ? c.workflow_run_id.startsWith(seg[1]) : c.workflow_run_id === seg[1]))
    }
    case 'POST workflow-runs/{id}/chats': {
      const { node = '', text = '' } = (body ?? {}) as { node?: string; text?: string }
      if (!text.trim()) return fail(400, 'text is empty')
      if (text.includes('FAIL')) return fail(502, 'the worker of this node does not answer: no session to fork')
      const existing = chats.find((c) => c.workflow_run_id === seg[1] && c.node === node)
      return { status: 202, body: { chat_id: existing?.id ?? 'chat-1', job_id: 'job-chat-new' } }
    }
    case 'POST workflow-runs/{id}/interrupt':
    case 'POST workflow-runs/{id}/terminate':
    case 'POST workflow-runs/{id}/archive':
    case 'POST workflow-runs/{id}/unarchive': {
      const d = runDetail(seg[1])
      return d ? ok(d.workflow_run) : fail(404, `workflow run ${seg[1]} not found`)
    }
    case 'GET chats/{id}': {
      const c = chats.find((x) => x.id === seg[1])
      if (!c) return fail(404, `chat ${seg[1]} not found`)
      if (scenarios.has('chaterror')) return fail(500, 'the worker of this chat does not answer')
      return ok({
        ...c,
        worker_connected: !scenarios.has('offline'),
        workflow_run_running: c.workflow_run_running && !scenarios.has('ended'),
        moves_to: scenarios.has('ended') ? undefined : c.moves_to,
      })
    }
    case 'GET workers':
      return ok(workerInfos)
    case 'GET plugins/ui':
      if (scenarios.has('nometa')) return ok({ version: 1, links: [] })
      return ok({
        version: 1,
        links: [
          { system: 'github', kind: 'issue', label: 'GitHub issue', icon: ['M8 1a7 7 0 1 0 0 14A7 7 0 0 0 8 1z'] },
          { system: 'github', kind: 'pull_request', label: 'GitHub pull request', icon: ['M8 1a7 7 0 1 0 0 14A7 7 0 0 0 8 1z'] },
          { system: 'jira', kind: 'issue', label: 'Jira issue', icon: ['M8 1l7 7-7 7-7-7z'] },
          { system: 'slack', kind: 'thread', label: 'Slack thread', icon: ['M2 2h12v9H6l-4 3z'] },
          { system: 'discord', kind: 'thread', label: 'Discord thread', icon: ['M2 2h12v9H6l-4 3z'] },
        ],
      })
    default:
      return unmocked
  }
}
