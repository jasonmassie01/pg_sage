// Capture each focused test, with no DOM, local runner paths or object dumps.
import { readFileSync } from 'node:fs'
import { basename } from 'node:path'
import { stripVTControlCharacters } from 'node:util'

const results = JSON.parse(readFileSync(process.argv[2], 'utf8'))
const counts = {}
const labels = new Set()
let failed = 0

for (const suite of results.testResults) {
  const file = basename(suite.name)
  const match = /^Upgrade(Handoff(Versions)?|ColdHistory|Inventory|Methods|ChoiceRefresh)\.test\.jsx$/
  if (!match.test(file) || file in counts) {
    throw new Error('Unexpected test file')
  }
  counts[file] = suite.assertionResults.length
  if (!counts[file] || suite.status !== 'passed') failed++
  for (const test of suite.assertionResults) {
    const { title, status } = test
    const issue = stripVTControlCharacters(test.failureMessages?.[0] ?? '')
      .split(/\n/, 1)[0].slice(0, 135)
    if (status !== 'passed' || !title || labels.has(file + title)) failed++
    labels.add(file + title)
    console.log('UPGRADE_UI ' + JSON.stringify({ file, title, status, issue }))
  }
}

const summary = {
  files: counts, passed: results.numPassedTests, failed: results.numFailedTests,
  skipped: results.numPendingTests, todo: results.numTodoTests, total: results.numTotalTests,
}
console.log('UPGRADE_SUMMARY ' + JSON.stringify(summary))
if (counts['UpgradeHandoff.test.jsx'] !== 78 || counts['UpgradeHandoffVersions.test.jsx'] !== 24 ||
  counts['UpgradeMethods.test.jsx'] !== 31 || counts['UpgradeChoiceRefresh.test.jsx'] !== 6 ||
  counts['UpgradeInventory.test.jsx'] !== 32 || counts['UpgradeColdHistory.test.jsx'] !== 23 ||
  Object.keys(counts).length !== 6 ||
  !results.success || labels.size !== summary.total || summary.passed !== summary.total ||
  summary.skipped !== 0 || summary.failed !== 0 || summary.todo !== 0 || failed) {
  process.exitCode = 1
}
