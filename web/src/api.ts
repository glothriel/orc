// Types and fetch helpers of the read API (internal/cp/dto.go).

export type Instance = {
  id: string
  definition: string
  definition_hash: string
  parent_id?: string
  parent_node?: string
  key?: string
  subject: string
  input?: Record<string, unknown>
  status: string
  output?: Record<string, unknown>
  error?: string
  created_at: string
  updated_at: string
  node?: string
}

export type State = {
  node: string
  steps: number
  visits: Record<string, number> | null
  budgets: Record<string, number> | null
  vars: Record<string, unknown> | null
  outputs: Record<string, Record<string, unknown>> | null
  ports: Record<string, string> | null
  event: unknown
}

export type NodeRun = {
  node: string
  visit: number
  status: string
  port?: string
  output?: Record<string, unknown>
  job_id?: string
  edge?: string
  error?: string
  started_at: string
  finished_at?: string
}

export type MapItem = {
  key: string
  needs: string[]
  group?: string
  child_id?: string
  attempt?: number
  status: string
  output?: Record<string, unknown>
}

export type MapExpansion = { node: string; run: string; items: MapItem[] }

export type DefNode = {
  id: string
  type: string
  ports: string[]
  budget?: string
  budget_max?: number
  attrs?: Record<string, unknown>
}

export type DefEdge = { from: string; port: string; to: string }

export type Definition = { name: string; hash: string; nodes: DefNode[]; edges: DefEdge[] }

export type InstanceDetail = {
  instance: Instance
  state: State | null
  definition: Definition
  node_runs: NodeRun[]
  maps: MapExpansion[]
}

export type JobEvent = { seq: number; kind: string; data: unknown; at: string }

export type EdgeInfo = {
  id: string
  version: string
  repos: string[]
  runners: string[]
  connected: boolean
  active_jobs: number
  last_seen: string
}

export const enc = encodeURIComponent

export async function getJSON<T>(path: string, signal?: AbortSignal): Promise<T> {
  const res = await fetch(path, { signal, headers: { Accept: 'application/json' } })
  if (!res.ok) {
    let msg = `${res.status} ${res.statusText}`
    try {
      const body = (await res.json()) as { error?: string }
      if (body.error) msg = body.error
    } catch {
      // not JSON
    }
    throw new Error(msg)
  }
  return (await res.json()) as T
}

export function formatTime(t?: string): string {
  if (!t || t.startsWith('0001-')) return ''
  return new Date(t).toLocaleString()
}
