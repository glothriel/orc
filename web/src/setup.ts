// The data of the Setup block, apart from the component.
import type { DefNode, JobEvent, JobWorkspace } from './api'
import { grantOf } from './useJobEvents.ts'

export type Repos = JobWorkspace['repos']

export type Setup = {
  declared: boolean
  tools: string[]
  proxies: Record<string, unknown>
  repos: Repos | null
}

// setupOf: the effective tools and proxies from the last grant event,
// else the declared ones of the node. repos is null until the workspace is known.
export function setupOf(node: DefNode, events: JobEvent[], repos: Repos | null): Setup {
  const grant = grantOf(events)
  if (grant) return { declared: false, tools: grant.tools, proxies: grant.access, repos }
  const caps = node.attrs?.tools
  return {
    declared: true,
    tools: caps && typeof caps === 'object' ? Object.keys(caps) : [],
    proxies: node.sandbox?.access ?? {},
    repos,
  }
}

const plural = (n: number, one: string, many: string) => `${n} ${n === 1 ? one : many}`

export function summaryOf(s: Setup): string {
  const parts = [plural(s.tools.length, 'tool', 'tools'), 'sandbox access: ' + plural(Object.keys(s.proxies).length, 'proxy', 'proxies')]
  if (s.repos) {
    const w = s.repos.filter((r) => !r.read_only).length
    parts.push(`${plural(s.repos.length, 'repository', 'repositories')} (${w} writable)`)
  } else parts.push('repositories not run yet')
  return parts.join(' · ')
}
