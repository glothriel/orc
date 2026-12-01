// Side panel of a node: its visits, output, error, agent prompt and the
// live transcript of the selected visit's job.
import { useState } from 'react'
import { type DefNode, type InstanceDetail, formatTime } from './api'
import { JSONView, Status } from './components'
import { Transcript } from './Transcript'

export function NodePanel({ detail, node, onClose }: { detail: InstanceDetail; node: DefNode; onClose: () => void }) {
  const runs = detail.node_runs.filter((r) => r.node === node.id).sort((a, b) => a.visit - b.visit)
  const [picked, setPicked] = useState<number | null>(null)
  const run = runs.find((r) => r.visit === picked) ?? runs[runs.length - 1]
  const output = run?.output
  const prompt = node.type === 'agent' && typeof output?.prompt === 'string' ? output.prompt : ''
  const shown = output && prompt ? Object.fromEntries(Object.entries(output).filter(([k]) => k !== 'prompt')) : output

  return (
    <aside className="panel">
      <div className="panel-head">
        <h2>{node.id}</h2>
        <span className="muted">{node.type}</span>
        <button onClick={onClose} aria-label="close">
          ×
        </button>
      </div>
      {runs.length === 0 ? (
        <p className="muted">Not run yet.</p>
      ) : (
        <>
          <h3>Visits</h3>
          <table className="visits">
            <tbody>
              {runs.map((r) => (
                <tr key={r.visit} className={r === run ? 'picked' : ''} onClick={() => setPicked(r.visit)}>
                  <td>#{r.visit}</td>
                  <td>
                    <Status status={r.status} />
                  </td>
                  <td>{r.port}</td>
                  <td className="muted small">{formatTime(r.started_at)}</td>
                </tr>
              ))}
            </tbody>
          </table>
          {run && (
            <>
              <p className="small muted">
                visit #{run.visit}
                {run.edge ? ` · edge ${run.edge}` : ''}
                {run.finished_at ? ` · finished ${formatTime(run.finished_at)}` : ''}
              </p>
              {run.error && <p className="error">{run.error}</p>}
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
        </>
      )}
    </aside>
  )
}
