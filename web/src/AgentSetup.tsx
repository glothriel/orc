// The Setup section of an agent node's panel: capabilities, egress proxies and repositories.
import { useEffect, useState } from 'react'
import { type DefNode, type JobEvent, type JobWorkspace, enc, getJSON } from './api'
import { Section } from './Section'
import { type Repos, setupOf, summaryOf } from './setup'

// useWorkspace reads the repositories of a job once; no job or a failed request is null.
function useWorkspace(jobId: string | undefined): Repos | null {
  const [got, setGot] = useState<{ jobId: string; repos: Repos } | null>(null)
  useEffect(() => {
    if (!jobId) return
    const ac = new AbortController()
    getJSON<JobWorkspace>(`/api/jobs/${enc(jobId)}/workspace`, ac.signal).then(
      (w) => setGot({ jobId, repos: w.repos ?? [] }),
      () => {},
    )
    return () => ac.abort()
  }, [jobId])
  return got && got.jobId === jobId ? got.repos : null
}

export function AgentSetup({ node, jobId, events }: { node: DefNode; jobId?: string; events: JobEvent[] }) {
  const repos = useWorkspace(jobId)
  const s = setupOf(node, events, repos)
  const proxies = Object.entries(s.proxies)
  return (
    <Section
      title="Setup"
      summary={
        <>
          {s.declared && <span className="t-tag">declared</span>} {summaryOf(s)}
        </>
      }
    >
      <div className="setup-grid">
        <div className="setup-title">Capabilities</div>
        <div>
          {s.capabilities.length === 0 && <span className="muted">none</span>}
          {s.capabilities.map((c) => (
            <span key={c} className="t-tag">
              {c}
            </span>
          ))}
        </div>
        <div className="setup-title">Proxies</div>
        <div>
          {proxies.length === 0 && <span className="muted">none</span>}
          {proxies.map(([n, v]) => (
            <span key={n} className="t-egress">
              <span className="t-tag">{n}</span> {v && typeof v === 'object' && Object.keys(v).length > 0 ? <code>{JSON.stringify(v)}</code> : null}
            </span>
          ))}
        </div>
        <div className="setup-title">Repositories</div>
        <div>
          {s.repos === null && <span className="muted">not run yet</span>}
          {s.repos?.length === 0 && <span className="muted">none</span>}
          {s.repos?.map((r) => (
            <div key={r.repo}>
              <code>{r.repo}</code>
              {r.branch && (
                <>
                  {' '}
                  <span className="muted">{r.branch}</span>
                </>
              )}
              {r.from && <span className="muted small"> from {r.from}</span>}{' '}
              <span className={'t-tag' + (r.read_only ? '' : ' writable')}>{r.read_only ? 'read-only' : 'writable'}</span>
            </div>
          ))}
        </div>
      </div>
    </Section>
  )
}
