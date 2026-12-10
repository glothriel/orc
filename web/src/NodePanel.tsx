// Side panel of a graph node: its node runs (pick one for its output, error,
// agent prompt and the live transcript of its job) and, for a map, its items.
import { useState } from 'react'
import type { DefNode, WorkflowRunDetail } from './api'
import { attentionOf, currentRun, isFailed, itemState, recoveredIn } from './attention'
import { nodeBudget } from './budgets'
import { EffectList, JSONView, Link, LinkIcon, Status, Time } from './components'
import { workflowRunPath } from './router'
import { duration, formatTime, useNow } from './time'
import { AgentSetup } from './AgentSetup'
import { Transcript } from './Transcript'
import { useJobEvents } from './useJobEvents'
import { useOpenChat } from './useChats'

export function NodePanel({ detail, node }: { detail: WorkflowRunDetail; node: DefNode }) {
  const now = useNow()
  const runs = detail.node_runs.filter((r) => r.node === node.id).sort((a, b) => a.number - b.number)
  const [picked, setPicked] = useState<number | null>(null)
  const run = runs.find((r) => r.number === picked) ?? runs[runs.length - 1]
  const cur = currentRun(detail)
  const fail = detail.workflow_run.status === 'running' ? detail.state?.failure : undefined
  const map = node.type === 'map' ? detail.maps.find((m) => m.node === node.id) : undefined
  const budget = nodeBudget(detail, node)
  const output = run?.output
  const prompt = node.type === 'agent' && typeof output?.prompt === 'string' ? output.prompt : ''
  const shown = output && prompt ? Object.fromEntries(Object.entries(output).filter(([k]) => k !== 'prompt')) : output
  // chats are only on running workflow runs
  const canChat =
    detail.workflow_run.status === 'running' && typeof output?.chat_session_id === 'string' && output.chat_session_id !== ''
  // one stream of the job's events for the setup block and the transcript
  const stream = useJobEvents(run?.job_id ?? null)
  const { open, error: chatError } = useOpenChat()
  const openChat = () => {
    if (run) open(detail.workflow_run.id, node.id, run.number)
  }

  return (
    <div className="node-panel">
      <div className="panel-head">
        {detail.workflow_run.parent_id && (
          <div className="panel-crumb">
            <Link to={workflowRunPath(detail.workflow_run.id)}>
              {detail.workflow_run.key} · {detail.workflow_run.subject}
            </Link>{' '}
            <span className="muted">
              (child workflow run of {detail.workflow_run.parent_id}, node {detail.workflow_run.parent_node})
            </span>
          </div>
        )}
        <div className="panel-title">
          <b>
            <code>{node.id}</code>
          </b>
          <span className="kind">{node.type}</span>
          {budget && (
            <span className={'budget-badge' + (budget.exhausted ? ' full' : '')} title={`budget ${budget.name}`}>
              {budget.name} {budget.used}/{budget.max}
            </span>
          )}
          {run && (
            <Status
              status={run.port ? (isFailed(run) ? 'failed' : 'done') : run === cur ? attentionOf(detail.workflow_run).state : run.status}
            />
          )}
          {run && <span className="small muted">{duration(run.started_at, run.finished_at, now)}</span>}
          <span className="grow" />
          {canChat && run && (
            <button
              className="chat-btn"
              onClick={openChat}
              title="a side chat with this agent, as of this node run; the workflow does not see it"
            >
              Chat with this agent
            </button>
          )}
        </div>
        {chatError && <div className="error small">{chatError}</div>}
      </div>
      {node.type === 'agent' && (
        <AgentSetup key={`${node.id}#${run?.number ?? ''}`} node={node} jobId={run?.job_id} events={stream.events} />
      )}
      {runs.length === 0 ? (
        <p className="muted">never run in this workflow run</p>
      ) : (
        <table className="node-runs">
          <tbody>
            {runs.map((r) => {
              const failed = isFailed(r)
              const blocking = failed && fail?.node === r.node && fail.number === r.number
              const rec = failed && !blocking ? recoveredIn(detail.node_runs, r) : undefined
              return (
                <tr key={r.number} className={r === run ? 'picked' : ''} onClick={() => setPicked(r.number)}>
                  <td>
                    <code>#{r.number}</code>
                  </td>
                  <td>
                    <Time at={r.started_at} />
                  </td>
                  <td>
                    {r === cur && r.status === 'running' ? (
                      <Status status={attentionOf(detail.workflow_run).state} />
                    ) : r.port ? (
                      <span className={'pill ' + (failed ? 'p-err' : 'p-ok')}>{r.port}</span>
                    ) : (
                      <Status status={r.status} />
                    )}
                  </td>
                  <td className="small">
                    {blocking && <span className="tag now">blocking now</span>}
                    {rec !== undefined && <span className="tag rec">recovered in #{rec}</span>} {r.error}
                  </td>
                </tr>
              )
            })}
          </tbody>
        </table>
      )}
      {map && (
        <>
          <h3>Items</h3>
          <table className="node-runs">
            <tbody>
              {map.items.map((it) => (
                <tr key={it.key}>
                  <td>{it.child_id ? <Link to={workflowRunPath(it.child_id)}>{it.key}</Link> : it.key}</td>
                  <td>
                    <Status status={itemState(it)} />
                  </td>
                  <td className="small muted">{it.needs.length ? `needs ${it.needs.join(', ')}` : ''}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </>
      )}
      {run && (
        <>
          <p className="small muted">
            number #{run.number} · started {formatTime(run.started_at)}
            {run.edge ? ` · edge ${run.edge}` : ''}
            {run.finished_at ? ` · finished ${formatTime(run.finished_at)}` : ''}
          </p>
          {((run.links?.length ?? 0) > 0 || (run.effects?.length ?? 0) > 0) && (
            <div className="cluster">
              <h3>Links and effects</h3>
              {run.links?.map((l) => (
                <div key={l.url} className="cluster-row">
                  <LinkIcon link={l} />
                  <a href={l.url} target="_blank" rel="noreferrer">
                    {l.label}
                  </a>
                  <span className="muted small">{l.kind?.replace('_', ' ')}</span>
                </div>
              ))}
              <div className="cluster-effects">
                <EffectList effects={run.effects} />
              </div>
            </div>
          )}
          <h3>Output</h3>
          <JSONView value={shown} />
          {prompt && (
            <details>
              <summary>Prompt</summary>
              <pre className="prompt">{prompt}</pre>
            </details>
          )}
          {run.job_id && (
            <Transcript key={run.job_id} jobId={run.job_id} stream={stream} title={node.type === 'agent' ? 'Transcript' : 'Job events'} />
          )}
        </>
      )}
    </div>
  )
}
