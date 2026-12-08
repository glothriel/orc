// The banner of a workflow run page by attention state: what blocks, since
// when and what a human must do; the path when it bubbled from a child.
import type { ReactNode } from 'react'
import type { Attention, WorkflowRunDetail, NodeRun } from '../api'
import { attentionOf, blockedWhy, currentRun, isFailed, nodeAt, ownFailure, recoveredIn } from '../attention'
import { Filters, Link, LinkIcon, Since } from '../components'
import { workflowRunPath } from '../router'
import { exhaustedBudgets } from '../budgets'

function Row({ label, children }: { label?: string; children: ReactNode }) {
  return (
    <div className="row">
      {label && <span className="lbl">{label}</span>}
      <span>{children}</span>
    </div>
  )
}

// Via is the path from this workflow run's map items down to the origin's node.
function Via({ a }: { a: Attention }) {
  if (!a.path?.length) return null
  return (
    <Row label="via">
      {a.path.map((p) => (
        <span key={p.workflow_run}>
          <Link to={workflowRunPath(p.workflow_run)} title={p.workflow_run}>
            <code>
              {p.node}[{p.key}]
            </code>
          </Link>
          {' ▸ '}
        </span>
      ))}
      <code>{nodeAt(a)}</code>
    </Row>
  )
}

// NodeAt is node#number of the workflow run's own current run, else the node.
function NodeAt({ a, run }: { a: Attention; run?: NodeRun }) {
  return run ? (
    <code>
      {run.node}#{run.number}
    </code>
  ) : (
    <code>{a.node}</code>
  )
}

// lastError is the latest failed run that no later node run recovered,
// leaving out the run named by skip (node#number).
function lastError(runs: NodeRun[], skip: string): NodeRun | undefined {
  let last: NodeRun | undefined
  for (const r of runs) {
    if (!isFailed(r) || `${r.node}#${r.number}` === skip || recoveredIn(runs, r) !== undefined) continue
    if (!last || r.started_at >= last.started_at) last = r
  }
  return last
}

// WaitBlock says in plain words what the run waits on, with its link; the raw filters sit in a disclosure.
function WaitBlock({ a }: { a: Attention }) {
  return (
    <>
      <div className="wait-on">
        <span className="wait-icon">⏳</span>
        <span>
          {a.waiting_on ? <>Waiting for {a.waiting_on.text}</> : <>Waiting for an event</>}
        </span>
        {a.waiting_on?.link && (
          <a className="wait-link" href={a.waiting_on.link.url} target="_blank" rel="noreferrer">
            <LinkIcon link={a.waiting_on.link} /> Open {a.waiting_on.link.label} ↗
          </a>
        )}
      </div>
      {a.waiting_for?.length ? (
        <details className="raw">
          <summary>details</summary>
          <Filters list={a.waiting_for} />
        </details>
      ) : null}
    </>
  )
}

function BudgetWarning({ detail }: { detail: WorkflowRunDetail }) {
  const ex = exhaustedBudgets(detail)
  if (ex.length === 0) return null
  return (
    <div className="budget-warning">
      ⚠ Budget spent:{' '}
      {ex.map((b) => (
        <b key={b.name}>
          {b.name} {b.used}/{b.max}{' '}
        </b>
      ))}
      — the workflow run left through the <code>exhausted</code> port.
    </div>
  )
}

export function Banner({ detail }: { detail: WorkflowRunDetail }) {
  const inst = detail.workflow_run
  const a = attentionOf(inst)
  const bubbled = !!a.path?.length
  const run = bubbled ? undefined : currentRun(detail)
  switch (a.state) {
    case 'done':
      return (
        <section className="banner done">
          <div className="head">Done</div>
          <Row>
            finished <Since at={a.since} />
          </Row>
        </section>
      )
    case 'failed':
      return (
        <section className="banner failed">
          <div className="head">Failed</div>
          <Via a={a} />
          <Row label="why">
            <b>{a.reason || inst.error || inst.status}</b>
          </Row>
          {!bubbled && a.node && (
            <Row label="node">
              <code>{nodeAt(a)}</code>
            </Row>
          )}
          <Row label="since">
            <Since at={a.since} />
          </Row>
        </section>
      )
    case 'working':
      return (
        <section className="banner working">
          <div className="head">Working</div>
          <Via a={a} />
          <Row label="node">
            <NodeAt a={a} run={run} />
            {run?.edge && (
              <>
                {' '}
                on edge <b>{run.edge}</b>
              </>
            )}
            {run?.waiting && <span className="muted"> ({run.waiting})</span>}, since <Since at={a.since} />
          </Row>
        </section>
      )
    case 'waiting':
      return (
        <section className="banner waiting">
          <div className="head">Waiting for a human</div>
          <Via a={a} />
          <Row label="node">
            <NodeAt a={a} run={run} /> since <Since at={a.since} />
          </Row>
          <WaitBlock a={a} />
        </section>
      )
    case 'blocked': {
      const f = ownFailure(detail, a)
      // the error behind an exhausted budget is the last failure not recovered
      const last = f && lastError(detail.node_runs, f.budget ? `${f.node}#${f.number}` : '')
      const why = blockedWhy(f, a)
      return (
        <section className="banner blocked">
          <div className="head">Blocked — needs you</div>
          <Via a={a} />
          <Row label="why">
            <b>{why}</b>
          </Row>
          {last && (
            <Row label="last error">
              <code>
                {last.node}#{last.number}
              </code>
              {last.error && last.error !== why ? `: ${last.error}` : ''}
            </Row>
          )}
          <Row label="since">
            <Since at={a.since} />
          </Row>
          <WaitBlock a={a} />
          <BudgetWarning detail={detail} />
        </section>
      )
    }
  }
}
