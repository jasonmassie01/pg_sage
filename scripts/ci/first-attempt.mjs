// Keep structured outcomes before diagnostic retries. Never archive free-form test output.
import { readFileSync } from 'node:fs'
import { parseStream } from './go-test-retry.mjs'

function outcome(pkg) {
  const failed = [], skipped = [], unfinished = []
  let passed = 0
  for (const [name, test] of pkg.tests) {
    if (test.action === 'pass') passed++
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

const { packages, malformed } = parseStream(readFileSync(0))
if (!packages.size || malformed) {
  console.error('empty or malformed Go test results')
  process.exitCode = 1
} else {
  const entries = Array.from(packages, ([name, pkg]) => [name, outcome(pkg)])
  console.log(JSON.stringify(Object.fromEntries(entries)))
}
