import assert from 'node:assert/strict'
import { test } from 'node:test'
import { findLinkIcon, type PluginUI } from './pluginUI.ts'

const ui: PluginUI = {
  version: 1,
  links: [{ system: 'github', kind: 'issue', label: 'GitHub issue', icon: ['M0 0Z'] }],
}

test('known system and kind', () => {
  assert.equal(findLinkIcon(ui, 'github', 'issue')?.label, 'GitHub issue')
})

test('unknown system or kind', () => {
  assert.equal(findLinkIcon(ui, 'github', 'nope'), undefined)
  assert.equal(findLinkIcon(ui, 'other', 'issue'), undefined)
  assert.equal(findLinkIcon(ui, undefined, undefined), undefined)
})

test('absent metadata', () => {
  assert.equal(findLinkIcon(undefined, 'github', 'issue'), undefined)
  assert.equal(findLinkIcon({ version: 1, links: [] }, 'github', 'issue'), undefined)
})
