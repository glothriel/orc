// Side panel of a graph node: its node runs (pick one for its output, error,
// agent prompt and the live transcript of its job) and, for a map, its items.
import { useState } from 'react'
import { type ChatView, type DefNode, type WorkflowRunDetail, enc, postJSON } from './api'
import { attentionOf, currentRun, isFailed, itemState, recoveredIn } from './attention'
import { JSONView, Link, Status, Time } from './components'
import { chatPath, workflowRunPath, navigate } from './router'
import { formatTime } from './time'
import { Transcript } from './Transcript'

export function NodePanel({ detail, node, onClose }: { detail: WorkflowRunDetail; node: DefNode; onClose: () => void }) {
  const runs = detail.node_runs.filter((r) => r.node === node.id).sort((a, b) => a.number - b.number)
  const [picked, setPicked] = useState<number | null>(null)
  const run = runs.find((r) => r.number === picked) ?? runs[runs.length - 1]
  const cur = currentRun(detail)
  const fail = detail.workflow_run.status === 'running' ? detail.state?.failure : undefined
  const map = node.type === 'map' ? detail.maps.find((m) => m.node === node.id) : undefined
  const output = run?.output
  const prompt = node.type === 'agent' && typeof output?.prompt === 'string' ? output.prompt : ''
  const shown = output && prompt ? Object.fromEntries(Object.entries(output).filter(([k]) => k !== 'prompt')) : output
  // chats are only on running workflow runs
  const canChat =
    detail.workflow_run.status === 'running' && typeof output?.chat_session_id === 'string' && output.chat_session_id !== ''
  const [chatError, setChatError] = useState('')
  const openChat = () => {
    if (!run) return
    postJSON<ChatView>(`/api/workflow-runs/${enc(detail.workflow_run.id)}/chats`, { node: node.id, number: run.number })
      .then((c) => navigate(chatPath(c.id)))
      .catch((e: Error) => setChatError(e.message))
  }

  return (
    <div className="node-panel">
      <div className="panel-head">
        <b>
          <code>{node.id}</code>
        </b>
        <span className="kind">{node.type}</span>
        <button onClick={onClose} aria-label="close">
          ×
        </button>
      </div>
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
          {canChat && (
            <p>
              <button onClick={openChat} title="a side chat with this agent, as of this run; the workflow does not see it">
                Chat with this agent
              </button>
              {chatError && <span className="error small"> {chatError}</span>}
            </p>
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
            <Transcript key={run.job_id} jobId={run.job_id} title={node.type === 'agent' ? 'Transcript' : 'Job events'} />
          )}
        </>
      )}
    </div>
  )
}
