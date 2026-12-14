// Pure helpers of screens.mjs: no browser, no process state.
import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'

const BINARY = 'chrome-headless-shell'

export const NO_CHROME_MESSAGE =
  `no Chrome found: set CHROME_BIN to a chrome-headless-shell (or Chrome) binary, ` +
  `or put ${BINARY} on PATH or in ~/.cache/ms-playwright`

// validateAction returns an error text, or '' when the action is valid.
function validateAction(a) {
  if (a === null || typeof a !== 'object' || Array.isArray(a)) return 'is not an object'
  const kinds = ['click', 'fill', 'wait'].filter((k) => k in a)
  if (kinds.length !== 1) return 'needs exactly one of click, fill, wait'
  const kind = kinds[0]
  if (kind === 'click') {
    return typeof a.click === 'string' && a.click ? '' : 'click needs a selector'
  }
  if (kind === 'fill') {
    if (typeof a.fill !== 'string' || !a.fill) return 'fill needs a selector'
    return typeof a.value === 'string' ? '' : 'fill needs a string value'
  }
  const w = a.wait
  if (typeof w === 'number') return Number.isFinite(w) && w >= 0 ? '' : 'wait needs ms >= 0'
  return typeof w === 'string' && w ? '' : 'wait needs ms or a selector'
}

// validateEntries returns the list of error texts for the entries (empty when valid).
export function validateEntries(entries) {
  if (!Array.isArray(entries)) return ['entries must be an array']
  if (entries.length === 0) return ['entries is empty']
  const errors = []
  const seen = new Set()
  entries.forEach((e, i) => {
    const where = `entry ${i}`
    if (e === null || typeof e !== 'object' || Array.isArray(e)) {
      errors.push(`${where}: is not an object`)
      return
    }
    if (typeof e.name !== 'string' || !/^[A-Za-z0-9][A-Za-z0-9._-]*$/.test(e.name)) {
      errors.push(`${where}: name must be a file name of letters, digits, ".", "_" or "-"`)
    } else if (seen.has(e.name)) {
      errors.push(`${where}: duplicate name ${e.name}`)
    } else {
      seen.add(e.name)
    }
    if (typeof e.url !== 'string' || !e.url) errors.push(`${where}: url is required`)
    if (e.actions !== undefined) {
      if (!Array.isArray(e.actions)) errors.push(`${where}: actions must be an array`)
      else
        e.actions.forEach((a, j) => {
          const err = validateAction(a)
          if (err) errors.push(`${where}: action ${j} ${err}`)
        })
    }
  })
  return errors
}

// parseArgs reads `<entries.json> [--out dir]`.
export function parseArgs(argv) {
  let file = ''
  let out = 'screens'
  for (let i = 0; i < argv.length; i++) {
    if (argv[i] === '--out') {
      out = argv[++i]
      if (!out) throw new Error('--out needs a directory')
    } else if (argv[i].startsWith('--')) {
      throw new Error(`unknown option ${argv[i]}`)
    } else if (file) {
      throw new Error('only one entries file is allowed')
    } else {
      file = argv[i]
    }
  }
  if (!file) throw new Error('usage: screens.mjs entries.json [--out dir]')
  return { file, out }
}

function isFile(p) {
  try {
    return fs.statSync(p).isFile()
  } catch {
    return false
  }
}

function findIn(dir, depth) {
  let names
  try {
    names = fs.readdirSync(dir, { withFileTypes: true })
  } catch {
    return ''
  }
  names.sort((a, b) => a.name.localeCompare(b.name))
  for (const n of names) {
    if (n.isFile() && n.name === BINARY) return path.join(dir, n.name)
  }
  if (depth > 0) {
    for (const n of names) {
      if (n.isDirectory()) {
        const found = findIn(path.join(dir, n.name), depth - 1)
        if (found) return found
      }
    }
  }
  return ''
}

// findChrome returns the Chrome binary: CHROME_BIN, else the first
// chrome-headless-shell on PATH or in ~/.cache/ms-playwright; '' if none.
export function findChrome({ env = process.env, home = os.homedir() } = {}) {
  if (env.CHROME_BIN) return isFile(env.CHROME_BIN) ? env.CHROME_BIN : ''
  for (const dir of (env.PATH ?? '').split(path.delimiter).filter(Boolean)) {
    const p = path.join(dir, BINARY)
    if (isFile(p)) return p
  }
  return findIn(path.join(home, '.cache', 'ms-playwright'), 3)
}

// overlayText joins the texts of a Vite error overlay.
export function overlayText(texts) {
  return texts.join('\n').trim()
}
