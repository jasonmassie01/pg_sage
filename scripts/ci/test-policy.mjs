import { execFileSync } from 'node:child_process'
import { readFileSync } from 'node:fs'
import { pathToFileURL } from 'node:url'

function rows(path, raw) {
  if (path.endsWith('.json')) return JSON.parse(raw)
  return raw.split(/\r?\n/).filter(line => line && !line.startsWith('#')).flatMap(line => {
    const [file, target, count] = line.split('\t')
    if (!/^\d+$/.test(count) || count.length > 3) throw new Error('invalid budget in ' + path)
    return Array(Number(count)).fill([file, target])
  })
}

export function changes(path, old, current) {
  const allowed = rows(path, old).map(row => JSON.stringify(row))
  const failures = []
  for (const row of rows(path, current)) {
    const i = allowed.indexOf(JSON.stringify(row))
    if (i === -1) failures.push(row[0] + ': ' + row[1])
    else allowed.splice(i, 1)
  }
  return failures
}

function review(base) {
  if (!/^[0-9a-f]{40}$/.test(base)) throw new Error('expected a base Git SHA')
  const git = (...args) => execFileSync('git', args, { encoding: 'utf8' })
  const paths = ['sidecar/.test-names', 'sidecar/.source-tests', 'sidecar/web/.wording-tests.json']
  for (const path of paths) {
    const current = readFileSync(path, 'utf8')
    // The first PR that introduces these limits has no older budget.
    if (!git('ls-tree', base, '--', path).trim()) continue
    const errors = changes(path, git('show', base + ':' + path), current)
    if (errors.length > 0) {
      console.error(path + ' may only shrink. Test behavior instead of adding exceptions.')
      console.error(errors.join('\n'))
      process.exitCode = 1
    }
  }
}

if (process.argv[1] && pathToFileURL(process.argv[1]).href === import.meta.url) {
  review(process.argv[2])
}
