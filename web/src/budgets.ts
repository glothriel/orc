// The budget of a node: its name, how much is used and whether it is spent.
import type { DefNode, WorkflowRunDetail } from './api'

export type NodeBudget = { name: string; used: number; max: number; exhausted: boolean }

export function nodeBudget(d: WorkflowRunDetail, node: DefNode): NodeBudget | undefined {
  if (!node.budget || !node.budget_max) return undefined
  const used = d.state?.budgets?.[node.budget] ?? 0
  return { name: node.budget, used, max: node.budget_max, exhausted: used >= node.budget_max }
}

export function exhaustedBudgets(d: WorkflowRunDetail): NodeBudget[] {
  const out: NodeBudget[] = []
  for (const n of d.workflow.nodes) {
    const b = nodeBudget(d, n)
    if (b?.exhausted && !out.some((x) => x.name === b.name)) out.push(b)
  }
  return out
}
