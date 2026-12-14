// A collapsed section of the node detail: a native details element whose
// summary has the title and a one-line summary of what is inside.
import type { ReactNode } from 'react'

export function Section({ title, summary, children }: { title: string; summary?: ReactNode; children: ReactNode }) {
  return (
    <details className="section">
      <summary>
        <b>{title}</b> {summary !== undefined && <span className="muted small">{summary}</span>}
      </summary>
      <div className="section-body">{children}</div>
    </details>
  )
}
