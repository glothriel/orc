// The selection of a run page: a node of one workflow run (the page's own,
// or a child's). The details panel shows it from either tab.
import type { WorkflowRunDetail } from './api'
import { currentRun } from './attention'

export type Selection = { run: string; node: string }

// defaultSelection is the active node of the workflow run, none once it ended.
export function defaultSelection(d: WorkflowRunDetail): Selection | null {
  const cur = currentRun(d)
  return cur ? { run: d.workflow_run.id, node: cur.node } : null
}
