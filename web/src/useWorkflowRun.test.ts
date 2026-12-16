import assert from 'node:assert/strict'
import { test } from 'node:test'
import type { AsyncChild, WorkflowRunDetail } from './api.ts'
import { shouldPoll } from './useWorkflowRun.ts'

const detail = (status: string, asyncs: Partial<AsyncChild>[]): WorkflowRunDetail =>
  ({ workflow_run: { status }, asyncs }) as unknown as WorkflowRunDetail

test('shouldPoll: a running workflow run or a running async child, also after the parent ended', () => {
  assert.equal(shouldPoll(null), false)
  assert.equal(shouldPoll(detail('running', [])), true)
  assert.equal(shouldPoll(detail('done', [])), false)
  assert.equal(shouldPoll(detail('done', [{ status: 'done' }])), false)
  assert.equal(shouldPoll(detail('done', [{ status: 'done' }, { status: 'running' }])), true)
})
