// Screenshots of UI pages: node scripts/screens.mjs entries.json [--out dir]
// entries.json: [{ "name": "home", "url": "http://localhost:5173/?mock=1",
//   "actions": [{ "click": "sel" }, { "fill": "sel", "value": "x" }, { "wait": 500 | "sel" }] }]
import fs from 'node:fs'
import path from 'node:path'
import { chromium } from 'playwright-core'
import { NO_CHROME_MESSAGE, findChrome, overlayText, parseArgs, validateEntries } from './screens-lib.mjs'

function fail(message) {
  console.error(message)
  process.exit(1)
}

let args
try {
  args = parseArgs(process.argv.slice(2))
} catch (e) {
  fail(e.message)
}

let entries
try {
  entries = JSON.parse(fs.readFileSync(args.file, 'utf8'))
} catch (e) {
  fail(`cannot read ${args.file}: ${e.message}`)
}
const invalid = validateEntries(entries)
if (invalid.length > 0) fail(invalid.join('\n'))

const chrome = findChrome()
if (!chrome) fail(NO_CHROME_MESSAGE)

fs.mkdirSync(args.out, { recursive: true })

async function runAction(page, a) {
  if ('click' in a) await page.click(a.click, { timeout: 10000 })
  else if ('fill' in a) await page.fill(a.fill, a.value, { timeout: 10000 })
  else if (typeof a.wait === 'number') await page.waitForTimeout(a.wait)
  else await page.waitForSelector(a.wait, { timeout: 10000 })
}

async function shoot(browser, entry) {
  const problems = []
  const page = await browser.newPage({ viewport: { width: 1440, height: 900 } })
  page.on('pageerror', (e) => problems.push(`page error: ${e.message}`))
  page.on('console', (m) => {
    if (m.type() === 'error') problems.push(`console error: ${m.text()}`)
  })
  try {
    await page.goto(entry.url, { waitUntil: 'networkidle', timeout: 30000 })
    for (const a of entry.actions ?? []) await runAction(page, a)
    const overlay = await page.evaluate(() =>
      Array.from(document.querySelectorAll('vite-error-overlay')).map((o) => o.shadowRoot?.textContent ?? ''),
    )
    if (overlay.length > 0) problems.push(`Vite error overlay: ${overlayText(overlay).slice(0, 500)}`)
    await page.screenshot({ path: path.join(args.out, `${entry.name}.png`) })
  } catch (e) {
    problems.push(e.message)
  } finally {
    await page.close()
  }
  return problems
}

let browser
try {
  browser = await chromium.launch({ executablePath: chrome })
} catch (e) {
  fail(`cannot start Chrome ${chrome}: ${e.message}\n${NO_CHROME_MESSAGE}`)
}
let failed = false
for (const entry of entries) {
  const problems = await shoot(browser, entry)
  if (problems.length === 0) {
    console.log(`${entry.name}: ${path.join(args.out, `${entry.name}.png`)}`)
  } else {
    failed = true
    for (const p of problems) console.error(`${entry.name}: ${p}`)
  }
}
await browser.close()
process.exit(failed ? 1 : 0)
