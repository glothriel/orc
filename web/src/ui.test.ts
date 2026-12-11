import assert from 'node:assert/strict'
import { test } from 'node:test'
import { defaultUI, normalizeUI } from './uiInfo.ts'

test('configured title and icon are kept', () => {
  assert.deepEqual(normalizeUI({ title: 'Acme', icon: '/api/ui/icon' }), { title: 'Acme', icon: '/api/ui/icon' })
})

test('empty or absent fields are the defaults', () => {
  assert.deepEqual(normalizeUI({ title: '', icon: '' }), defaultUI)
  assert.deepEqual(normalizeUI(undefined), defaultUI)
  assert.deepEqual(normalizeUI({ title: 'Acme' }), { title: 'Acme', icon: '' })
})
