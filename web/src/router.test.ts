import assert from 'node:assert/strict'
import { test } from 'node:test'
import { parseRoute, workflowRunPath } from './router.ts'

test('workflow run tabs', () => {
  assert.deepEqual(parseRoute('/workflow-runs/a'), { page: 'workflow run', id: 'a', tab: 'steps' })
  assert.deepEqual(parseRoute('/workflow-runs/a/graph'), { page: 'workflow run', id: 'a', tab: 'graph' })
  assert.equal(workflowRunPath('a'), '/workflow-runs/a')
  assert.equal(workflowRunPath('a', 'graph'), '/workflow-runs/a/graph')
})
