// Side panel of a graph node: its node runs (pick one for its output, error,
// agent prompt and the live transcript of its job) and, for a map, its items.
import { AsyncDots } from './graph/AsyncDots'
import { Fragment, useContext, useState } from 'react'
import type { AsyncChild, DefNode, WorkflowRunDetail } from './api'
import { nodeRunInfo } from './graph/nodeRuns'
import { asyncState, attentionOf, currentRun, isFailed, itemState, recoveredIn } from './attention'
import { nodeBudget } from './budgets'
import { EffectList, JSONView, Link, LinkIcon, Status, Time } from './components'
import { workflowRunPath } from './router'
import { duration, formatTime, useNow } from './time'
import { AgentSetup } from './AgentSetup'
import { Section } from './Section'
import { Transcript } from './Transcript'
import { useJobEvents } from './useJobEvents'
import { ChatsContext, chatFor, type OpenChat } from './useChats'

export function NodePanel({ detail, node, openChat }: { detail: WorkflowRunDetail; node: DefNode; openChat: OpenChat }) {
  const runs = detail.node_runs.filter((r) => r.node === node.id).sort((a, b) => a.number - b.number)
  const [picked, setPicked] = useState<number | null>(null)
  const run = runs.find((r) => r.number === picked) ?? runs[runs.length - 1]
  const now = useNow(!!run && (!run.finished_at || run.finished_at.startsWith('0001-')))
  const cur = currentRun(detail)
  const fail = detail.workflow_run.status === 'running' ? detail.state?.failure : undefined
  const map = node.type === 'map' ? detail.maps.find((m) => m.node === node.id) : undefined
  const kids = node.type === 'async' ? (detail.asyncs ?? []).filter((c) => c.node === node.id).sort((a, b) => b.node_run - a.node_run) : []
  const kid = kids.find((c) => c.node_run === run?.number)
  const budget = nodeBudget(detail, node)
  const output = run?.output
  const prompt = node.type === 'agent' && typeof output?.prompt === 'string' ? output.prompt : ''
  const shown = output && prompt ? Object.fromEntries(Object.entries(output).filter(([k]) => k !== 'prompt')) : output
  const chatList = useContext(ChatsContext)
  const hasChat = !!chatFor(chatList, detail.workflow_run.id, node.id)
  const canStart =
    detail.workflow_run.status === 'running' && typeof output?.chat_session_id === 'string' && output.chat_session_id !== ''
  const canChat = hasChat || canStart
  // one stream of the job's events for the setup block and the transcript
  const stream = useJobEvents(run?.job_id ?? null, !!run && (!run.finished_at || run.finished_at.startsWith('0001-')))

  return (
    <div className="node-panel">
      <div className="panel-head">
        <div className="panel-title">
          {detail.workflow_run.parent_id && (
            <Link
              to={workflowRunPath(detail.workflow_run.parent_id)}
              className="parent-icon"
              title={`child workflow run of ${detail.workflow_run.parent_id}, started by node ${detail.workflow_run.parent_node}: open the parent workflow run`}
              aria-label={`parent workflow run ${detail.workflow_run.parent_id}, node ${detail.workflow_run.parent_node}`}
            >
              ↰
            </Link>
          )}
          <b>
            <code>{node.id}</code>
          </b>
          <span className="kind">{node.type}</span>
          {node.type === 'async' && <AsyncDots states={nodeRunInfo(detail).nodes.get(node.id)?.asyncChildren ?? []} />}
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
          {run?.worker && <span className="small muted">worker {run.worker}</span>}
          <span className="grow" />
          {canChat && run && (
            <button
              className="chat-btn"
              onClick={() => openChat(detail.workflow_run.id, node.id)}
              title={
                detail.workflow_run.status === 'running'
                  ? 'a side chat with this agent, as of this node run; the workflow does not see it'
                  : 'open the chat with this agent (read-only: the workflow run has ended)'
              }
              aria-label="chat"
            >
              💬
            </button>
          )}
        </div>
      </div>
      {runs.length === 0 && <p className="muted">never run in this workflow run</p>}
      {runs.length > 0 && (
        <Section
          title="Node runs"
          summary={`${runs.length} · ${runs.filter((r) => r.port && isFailed(r)).length} failed · last ${duration(runs[runs.length - 1].started_at, runs[runs.length - 1].finished_at, now)}`}
        >
          <table className="node-runs">
            <tbody>
              {runs.map((r) => {
                const failed = isFailed(r)
                const blocking = failed && fail?.node === r.node && fail.number === r.number
                const rec = failed && !blocking ? recoveredIn(detail.node_runs, r) : undefined
                const ended = r.finished_at && !r.finished_at.startsWith('0001-')
                return (
                  <tr key={r.number} className={r === run ? 'picked' : ''} onClick={() => setPicked(r.number)}>
                    <td>
                      <code>#{r.number}</code>
                    </td>
                    <td title={`started ${formatTime(r.started_at)}${ended ? `\nfinished ${formatTime(r.finished_at!)}` : ''}`}>
                      <Time at={r.started_at} />
                    </td>
                    <td className="small muted">{duration(r.started_at, r.finished_at, now)}</td>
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
        </Section>
      )}
      {node.type === 'agent' && (
        <AgentSetup key={`${node.id}#${run?.number ?? ''}`} node={node} jobId={run?.job_id} events={stream.events} />
      )}
      {run && (run.links?.length ?? 0) + (run.effects?.length ?? 0) > 0 && (
        <Section title="Links and effects" summary={`${run.links?.length ?? 0} links · ${run.effects?.length ?? 0} effects`}>
          <div className="cluster">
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
        </Section>
      )}
      {prompt && (
        <Section title="Prompt" summary={`${prompt.split('\n').length} lines`}>
          <pre className="prompt">{prompt}</pre>
        </Section>
      )}
      {run?.job_id && stream.events.length > 0 && (
        <Section
          title={node.type === 'agent' ? 'Transcript' : 'Job events'}
          summary={`${stream.events.length} events${stream.live ? ' · live' : ''}`}
        >
          <Transcript key={run.job_id} jobId={run.job_id} stream={stream} />
        </Section>
      )}
      {node.type === 'async' && runs.length > 0 && (
        <Section title="Child workflow runs" summary={kids.length ? `${kids.length} · latest ${asyncState(kids[0])}` : 'none'}>
          {kids.length === 0 ? (
            <p className="muted small">no child workflow run was started</p>
          ) : (
            <table className="node-runs">
              <tbody>
                {kids.map((c) => {
                  const v = typeof c.output?.verdict === 'string' ? c.output.verdict : ''
                  const going = c.status === 'running'
                  const mark = c === kid ? 'picked' : ''
                  return (
                    <Fragment key={c.node_run}>
                      <tr className={mark} onClick={() => setPicked(c.node_run)}>
                        <td>
                          <code className="async-mark">#{c.node_run}</code>
                        </td>
                        <td>
                          <Status status={asyncState(c)} />
                        </td>
                        <td className="small muted">{duration(c.created_at, going ? undefined : c.updated_at, now)}</td>
                        <td>{v && <span className="pill p-ok">{v}</span>}</td>
                        <td className="small">
                          <Link to={workflowRunPath(c.child_id)}>open ↗</Link>
                        </td>
                      </tr>
                      {c.error && (
                        <tr className={mark} onClick={() => setPicked(c.node_run)}>
                          <td />
                          <td colSpan={4} className="small" style={{ color: 'var(--failed)' }}>
                            {c.error}
                          </td>
                        </tr>
                      )}
                    </Fragment>
                  )
                })}
              </tbody>
            </table>
          )}
        </Section>
      )}
      {kid?.inline && kid.job_id && <AsyncTranscript key={kid.job_id} child={kid} />}
      {kid && !kid.inline && (
        <p className="muted small">
          This child workflow run has its own nodes and transcripts: <Link to={workflowRunPath(kid.child_id)}>open {kid.child_id}</Link>
        </p>
      )}
      {map && (
        <Section title="Map items" summary={`${map.items.length} items · runs workflow ${map.run}`}>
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
        </Section>
      )}
      {run && (
        <Section title="Output" summary={output ? Object.keys(output).slice(0, 4).join(', ') : 'none'}>
          <JSONView value={shown} />
        </Section>
      )}
    </div>
  )
}

// AsyncTranscript is the transcript of the inner node of an inline child, in the panel of its async node.
function AsyncTranscript({ child }: { child: AsyncChild }) {
  const stream = useJobEvents(child.job_id ?? null, child.status === 'running')
  if (stream.events.length === 0) return null
  return (
    <Section title="Transcript" summary={`child #${child.node_run} · ${stream.events.length} events${stream.live ? ' · live' : ''}`}>
      <Transcript key={child.job_id} jobId={child.job_id!} stream={stream} />
    </Section>
  )
}
