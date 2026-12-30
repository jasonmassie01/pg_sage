// Keep structured outcomes before diagnostic retries. Never archive free-form test output.
import { readFileSync, renameSync, writeFileSync } from 'node:fs'
import { parseStream, triage } from './go-test-retry.mjs'

function outcome(pkg) {
  const failed = [], skipped = [], unfinished = []
  let passed = 0
  for (const [name, test] of pkg.tests) {
    if (!test.started) unfinished.push(name)
    else if (test.action === 'pass') passed++
    else if (test.action === 'fail') failed.push(name)
    else if (test.action === 'skip') skipped.push(name)
    else unfinished.push(name)
  }
  let state = 'incomplete'
  if (pkg.failedBuild) state = 'build-fail'
  else if (pkg.started && !pkg.conflict && !unfinished.length) {
    if (pkg.failed) state = 'fail'
    else if (pkg.passed && !failed.length) state = 'pass'
    else if (pkg.skipped && !pkg.tests.size) state = 'skip'
  }
  return { state, passed, failed, skipped, unfinished,
    coverage: pkg.coverage ?? null, markers: [...pkg.markers] }
}

function save(stream, packages, inventory, target) {
  const options = { inventory: readFileSync(inventory, 'utf8'), success: true }
  const verifiedFirstPass = triage(stream, options).blocked.length === 0
  const temporary = target + '.tmp'
  writeFileSync(temporary, JSON.stringify({ verifiedFirstPass, packages }), { flag: 'wx' })
  renameSync(temporary, target)
}

const stream = parseStream(readFileSync(0))
const { packages, malformed } = stream
if (!packages.size || malformed) {
  console.error('empty or malformed Go test results')
  process.exitCode = 1
} else {
  const entries = Array.from(packages, ([name, pkg]) => [name, outcome(pkg)])
  const data = Object.fromEntries(entries)
  if (process.argv.length === 2) console.log(JSON.stringify(data))
  else save(stream, data, process.argv[2], process.argv[3])
}
