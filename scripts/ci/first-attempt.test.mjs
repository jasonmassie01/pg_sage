import { test } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { spawnSync } from 'node:child_process'
import { fileURLToPath } from 'node:url'

const file = name => fileURLToPath(new URL(name, import.meta.url))
const ci = readFileSync(file('../../.github/workflows/ci.yml'), 'utf8').replaceAll('\r', '')
const job = name => ci.split('\n  ' + name + ':\n')[1].split(/\n  [a-z-]+:\n/)[0]
const row = (Action, Package, Test, Output) => JSON.stringify({ Action, Package, Test, Output })
const output = text => row('output', 'a', undefined, text)
function report(lines) {
  return spawnSync(process.execPath, [file('first-attempt.mjs')], {
    input: lines.join('\n') + '\n', encoding: 'utf8',
  })
}

test('keeps first failures, skips and coverage separate across package workers', () => {
  const result = report([
    row('start', 'a'), row('start', 'b'), row('run', 'a', 'TestX'), row('run', 'b', 'TestX'),
    row('output', 'a', 'TestX', 'foo_test.go:78: SKIP THIS private diagnostic\n'),
    row('output', 'b', 'TestX', 'ignored coverage: 10% of statements\n'),
    row('skip', 'a', 'TestX'), row('fail', 'b', 'TestX'), row('fail', 'b'),
    row('run', 'a', 'TestY'), row('pass', 'a', 'TestY'), output('TODO PENDING\n'),
    output('coverage: 0.0% of statements\n'), row('pass', 'a'),
  ])
  assert.equal(result.status, 0, result.stderr)
  assert.doesNotMatch(result.stdout, /private diagnostic|ignored coverage/)
  const data = JSON.parse(result.stdout)
  assert.deepEqual(data.a, {
    state: 'pass', passed: 1, failed: [], skipped: ['TestX'], unfinished: [],
    coverage: 0, markers: ['SKIP', 'TODO', 'PENDING'],
  })
  assert.deepEqual(data.b, {
    state: 'fail', passed: 0, failed: ['TestX'], skipped: [], unfinished: [],
    coverage: null, markers: [],
  })
})

test('reports truncated, build-only, no-test and contradictory packages separately', () => {
  const result = report([row('start', 'a'), row('run', 'a', 'TestLost'),
    row('start', 'b'), row('skip', 'b'), '{"Action":"build-fail","ImportPath":"c"}',
    row('start', 'd'), row('pass', 'd'), row('fail', 'd')])
  assert.equal(result.status, 0, result.stderr)
  const { a, b, c, d } = JSON.parse(result.stdout)
  assert.equal(a.state, 'incomplete')
  assert.deepEqual(a.unfinished, ['TestLost'])
  assert.equal(b.state, 'skip')
  assert.deepEqual(b.skipped, [])
  assert.equal(c.state, 'build-fail')
  assert.equal(d.state, 'incomplete')
})

for (const bad of [[], ['{'], ['null'], [row('oops', 'p')]]) {
  test('refuses empty or malformed evidence ' + JSON.stringify(bad), () => {
    const result = report(bad)
    assert.equal(result.status, 1)
    assert.match(result.stderr, /empty or malformed Go test results/)
    assert.equal(result.stdout, '')
  })
}

test('the full PR includes the untagged path while retaining the rehearsal and arm64', () => {
  const standard = job('standard').split('needs:')[0]
  assert.match(standard, /github\.event_name == 'pull_request'/)
  assert.ok(standard.includes("contains(github.event.pull_request.labels.*.name, 'ci:full')"))
  assert.match(standard, /github\.event_name == 'workflow_dispatch' && inputs\.release_rehearsal/)
  assert.match(job('test-arm64'), /go test -count=1 -v -cover /)
})

for (const [name, reports] of [
  ['standard', ['standard']], ['test', ['unit', 'e2e']],
  ['integration-matrix', ['integration', 'e2e']],
]) {
  test('saves only initial test summaries for ' + name, () => {
    const body = job(name)
    for (const key of reports) {
      const start = body.indexOf('> ../' + key + '.json')
      const save = body.indexOf('first-attempt.mjs < ../' + key + '.json')
      const gate = body.indexOf('go-test-stream.mjs ../' + key + '.json')
      assert.ok(start > 0 && save > start && gate > save, key)
    }
    const part = body.split('name: Save first attempts')[1].split('\n      - ')[0]
    assert.ok(part.includes('!cancelled()'))
    assert.ok(part.includes('actions/upload-artifact@v4'))
    assert.ok(part.includes('runner.temp }}/first-*.json'))
    assert.ok(part.includes('if-no-files-found: error'))
    assert.ok(!part.includes('continue-on-error'))
  })
}

test('a terminal test without its run can never count as passed', () => {
  const result = report([row('start', 'a'), row('pass', 'a', 'TestX'), row('pass', 'a')])
  const { a } = JSON.parse(result.stdout)
  assert.equal(a.state, 'incomplete')
  assert.equal(a.passed, 0)
  assert.deepEqual(a.unfinished, ['TestX'])
})

test('every summary checks its package list and writes only a complete file', async () => {
  const fs = await import('node:fs')
  const { join } = await import('node:path')
  const { tmpdir } = await import('node:os')
  const dir = fs.mkdtempSync(join(tmpdir(), 'first-attempt-'))
  const packages = join(dir, 'packages')
  const output = join(dir, 'first-unit.json')
  const check = input => spawnSync(process.execPath, [file('first-attempt.mjs'), packages, output],
    { encoding: 'utf8', input })
  const read = () => JSON.parse(readFileSync(output, 'utf8'))
  const stream = [row('start', 'a'), row('run', 'a', 'TestX'),
    row('pass', 'a', 'TestX'), row('pass', 'a')].join('\n')
  try {
    fs.writeFileSync(packages, 'a 1 0\nb 1 0\n')
    assert.equal(check('{').status, 1)
    assert.deepEqual(fs.readdirSync(dir), ['packages'])
    assert.equal(check(stream).status, 0)
    assert.equal(read().verifiedFirstPass, false)
    assert.equal(read().packages.a.passed, 1)
    fs.unlinkSync(output)
    fs.writeFileSync(packages, 'a 1 0\n')
    assert.equal(check(stream).status, 0)
    assert.equal(read().verifiedFirstPass, true)
  } finally {
    for (const path of [output, packages]) if (fs.existsSync(path)) fs.unlinkSync(path)
    fs.rmdirSync(dir)
  }
})

test('the reporter uses each inventory and keeps all standard diagnostics', () => {
  for (const key of ['standard', 'unit', 'integration', 'e2e']) {
    const run = 'first-attempt.mjs < ../' + key + '.json'
    const lines = ci.split(run).slice(1)
    assert.equal(lines.length, key === 'e2e' ? 2 : 1)
    for (const text of lines) {
      const command = text.split('\n').slice(0, 2).join(' ')
      assert.ok(command.includes('../' + key + '.packages'))
      assert.ok(command.includes('"$RUNNER_TEMP/first-' + key + '.json"'))
      assert.ok(!command.includes('>'))
      if (key === 'standard') assert.ok(command.includes('|| status=1'))
    }
  }
})
