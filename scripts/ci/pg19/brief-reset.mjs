import { readFileSync } from 'node:fs'
import { basename } from 'node:path'
import { stripVTControlCharacters } from 'node:util'

const read = path => JSON.parse(readFileSync(path, 'utf8'))
const data = read(process.argv[2])
const expected = new Map([
  ['UpgradeLockAdvice.test.jsx', 28], ['UpgradeMethods.test.jsx', 31],
  ['UpgradeLockAction.test.jsx', 63], ['UpgradeSettingScope.test.jsx', 61],
  ['UpgradeSourceAction.test.jsx', 43],
])
const names = new Set()
const tags = new Set()
let valid = true
for (const suite of data.testResults) {
  const file = basename(suite.name)
  if (suite.assertionResults.length !== expected.get(file)) throw new Error('Wrong test suite')
  expected.delete(file)
  for (const test of suite.assertionResults) {
    const { title, status } = test
    const issue = stripVTControlCharacters(test.failureMessages?.[0] ?? '')
      .split(/\n/, 1)[0].slice(0, 120)
    console.log('SAY_UI ' + JSON.stringify({ file, title, status, issue }))
    if (file === 'UpgradeLockAdvice.test.jsx') {
      if (!/^L(0[1-9]|1[0-9]|2[0-8]) /.test(title)) valid = false
      tags.add(title.slice(0, 3))
    }
    if (file === 'UpgradeLockAction.test.jsx') {
      if (!/^(A[0-2]\d|M(0[1-9]|1[0-9]|2[0-4])|C0[1-6]|B0[1-3]) /.test(title)) valid = false
      tags.add(title.slice(0, 3))
    }
    if (file === 'UpgradeSettingScope.test.jsx') {
      const pattern = /^(S(0[1-9]|1[0-9]|20)|T(0[1-9]|1[0-9]|2[0-4])|G(0[1-9]|1[0-7])) /
      if (!pattern.test(title)) valid = false
      tags.add(title.slice(0, 3))
    }
    if (file === 'UpgradeSourceAction.test.jsx') {
      if (!/^R(0[1-9]|[1-3]\d|4[0-3]) /.test(title)) valid = false
      tags.add(title.slice(0, 3))
    }
    if (!title || names.has(title) || status !== 'passed') valid = false
    names.add(title)
  }
}

const coverage = {}
for (const [path, summary] of Object.entries(read('coverage/coverage-summary.json'))) {
  const file = basename(path)
  if (/^Upgrade(Page|Settings|SettingsCheck)\.jsx?$/.test(file)) coverage[file] = summary
}
const result = {
  passed: data.numPassedTests, failed: data.numFailedTests,
  skipped: data.numPendingTests, todo: data.numTodoTests, total: data.numTotalTests, coverage,
}
console.log('SAY_SUMMARY ' + JSON.stringify(result))
if (!data.success || expected.size || tags.size !== 195 || names.size !== 226 || !valid ||
    result.passed !== 226 || result.total !== 226 || result.skipped || result.todo ||
    result.failed || Object.keys(coverage).length !== 3) process.exitCode = 1
