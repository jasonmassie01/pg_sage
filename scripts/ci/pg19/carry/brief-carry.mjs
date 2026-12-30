import { readFileSync } from 'node:fs'
import { basename } from 'node:path'
import { stripVTControlCharacters } from 'node:util'

const read = path => JSON.parse(readFileSync(path, 'utf8'))
const data = read(process.argv[2])
const expected = new Set(['H01', 'H02', 'H03', 'H04', 'H05'])
const cases = data.testResults[0]?.assertionResults
if (data.testResults.length !== 1 || basename(data.testResults[0].name) !==
    'UpgradeCarry.test.jsx' || cases?.length !== 5) throw new Error('Wrong carry test scope')
for (const { title, status, failureMessages } of cases) {
  if (!expected.delete(title.slice(0, 3))) throw new Error('Unexpected test tag')
  const issue = stripVTControlCharacters(failureMessages?.[0] ?? '')
    .split(/\n/, 1)[0].slice(0, 160)
  console.log('CARRY_UI ' + JSON.stringify({ title, status, issue }))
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
console.log('CARRY_SUMMARY ' + JSON.stringify(result))
if (!data.success || expected.size || cases.some(t => t.status !== 'passed') ||
    result.passed !== 5 || result.total !== 5 || result.skipped || result.todo ||
    result.failed || Object.keys(coverage).length !== 3) process.exitCode = 1
