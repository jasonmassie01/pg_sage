import { readFileSync } from 'node:fs'
import { basename } from 'node:path'
import { stripVTControlCharacters } from 'node:util'

const read = path => JSON.parse(readFileSync(path, 'utf8'))
const data = read(process.argv[2])
const expected = new Map([
  ['UpgradeHandoff.test.jsx', 78], ['UpgradeHandoffVersions.test.jsx', 24],
  ['UpgradeMethods.test.jsx', 31], ['UpgradeChoiceRefresh.test.jsx', 6],
  ['UpgradeInventory.test.jsx', 32], ['UpgradeColdHistory.test.jsx', 23],
  ['UpgradeSavedLink.test.jsx', 19], ['UpgradeHistoryNav.test.jsx', 12],
  ['UpgradeSavedFilters.test.jsx', 26], ['UpgradeHistoryAddress.test.jsx', 22],
])
const names = new Set()
let valid = true
for (const suite of data.testResults) {
  const file = basename(suite.name)
  if (suite.assertionResults.length !== expected.get(file)) throw new Error('Wrong test suite')
  expected.delete(file)
  for (const test of suite.assertionResults) {
    const { title, status } = test
    const issue = stripVTControlCharacters(test.failureMessages?.[0] ?? '')
      .split(/\n/, 1)[0].slice(0, 120)
    console.log('LINK_UI ' + JSON.stringify({ file, title, status, issue }))

    if (!title || names.has(file + title) || status !== 'passed') valid = false
    names.add(file + title)
  }
}

const coverage = {}
for (const [path, summary] of Object.entries(read('coverage/coverage-summary.json'))) {
  const file = basename(path)
  if (/^(UpgradePage|UpgradeHandoff|routeRender)\.jsx$/.test(file) || file === 'upgradeHistory.js') {
    coverage[file] = summary
  }
}
const result = {
  passed: data.numPassedTests, failed: data.numFailedTests,
  skipped: data.numPendingTests, todo: data.numTodoTests, total: data.numTotalTests, coverage,
}
console.log('LINK_SUMMARY ' + JSON.stringify(result))
if (!data.success || expected.size || names.size !== 273 || !valid ||
    result.passed !== 273 || result.total !== 273 || result.skipped || result.todo ||
    result.failed || Object.keys(coverage).length !== 4) process.exitCode = 1
