import assert from 'node:assert/strict'
import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import test from 'node:test'
import { findChrome, parseArgs, validateEntries } from './screens-lib.mjs'

test('validateEntries accepts valid entries', () => {
  const errs = validateEntries([
    { name: 'a', url: 'http://x/' },
    { name: 'b.1', url: 'http://x/', actions: [{ click: 'b' }, { fill: 'i', value: 'v' }, { wait: 5 }, { wait: '#x' }] },
  ])
  assert.deepEqual(errs, [])
})

test('validateEntries reports problems', () => {
  assert.equal(validateEntries({}).length, 1)
  assert.equal(validateEntries([]).length, 1)
  const errs = validateEntries([
    { name: '../x', url: 'u' },
    { name: 'a' },
    { name: 'a', url: 'u' },
    { name: 'a', url: 'u' },
    { name: 'c', url: 'u', actions: [{ click: 'a', wait: 1 }, { fill: 's' }, { wait: -1 }, 3] },
  ])
  assert.equal(errs.length, 8)
  assert.match(errs[0], /entry 0: name/)
  assert.match(errs.join('\n'), /duplicate name a/)
})

test('parseArgs', () => {
  assert.deepEqual(parseArgs(['e.json']), { file: 'e.json', out: 'screens' })
  assert.deepEqual(parseArgs(['--out', 'd', 'e.json']), { file: 'e.json', out: 'd' })
  assert.throws(() => parseArgs([]))
  assert.throws(() => parseArgs(['e.json', '--bogus']))
  assert.throws(() => parseArgs(['a', 'b']))
})

test('findChrome', () => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'screens-'))
  try {
    const bin = path.join(tmp, 'bin')
    fs.mkdirSync(bin)
    const cache = path.join(tmp, '.cache', 'ms-playwright', 'chromium_headless_shell-1', 'chrome-linux')
    fs.mkdirSync(cache, { recursive: true })
    const inCache = path.join(cache, 'chrome-headless-shell')
    fs.writeFileSync(inCache, '')
    const explicit = path.join(tmp, 'mychrome')
    fs.writeFileSync(explicit, '')

    assert.equal(findChrome({ env: { PATH: '' }, home: tmp }), inCache)
    assert.equal(findChrome({ env: { PATH: '', CHROME_BIN: explicit }, home: tmp }), explicit)
    assert.equal(findChrome({ env: { PATH: '', CHROME_BIN: path.join(tmp, 'missing') }, home: tmp }), '')
    const onPath = path.join(bin, 'chrome-headless-shell')
    fs.writeFileSync(onPath, '')
    assert.equal(findChrome({ env: { PATH: bin }, home: tmp }), onPath)
    assert.equal(findChrome({ env: { PATH: '' }, home: path.join(tmp, 'none') }), '')
  } finally {
    fs.rmSync(tmp, { recursive: true, force: true })
  }
})
