import { readFileSync } from 'node:fs'
import { basename } from 'node:path'
import { stripVTControlCharacters } from 'node:util'

const report = JSON.parse(readFileSync(process.argv[2], 'utf8'))
for (const file of report.testResults) {
  const suite = basename(file.name)
  for (const test of file.assertionResults) {
    const name = test.fullName.trim()
    const row = {
      suite, name, status: test.status, duration: test.duration,
      failures: test.failureMessages.length,
    }
    console.log('SCREEN ' + JSON.stringify(row))
    for (const message of test.failureMessages) {
      const reason = stripVTControlCharacters(message).split('\n').slice(0, 4).join(' ')
      console.log('SCREEN_ERROR ' + JSON.stringify({ name, reason: reason.slice(0, 450) }))
    }
  }
}
const counts = {
  suites: report.testResults.length, passed: report.numPassedTests,
  failed: report.numFailedTests, pending: report.numPendingTests,
  todo: report.numTodoTests, total: report.numTotalTests, ok: report.success,
}
console.log('SCREEN_TOTAL ' + JSON.stringify(counts))
if (counts.suites !== 7 || counts.total !== 103 || counts.passed !== counts.total ||
    counts.failed !== 0 || counts.pending !== 0 || counts.todo !== 0 || !counts.ok) {
  process.exitCode = 1
}
