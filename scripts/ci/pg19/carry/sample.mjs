// Assemble only complete, measured fixture briefs after the test container is retired.
import { strict as assert } from 'node:assert'
import { createHash } from 'node:crypto'
import { readFileSync, writeFileSync } from 'node:fs'

const hash = data => createHash('sha256').update(data).digest('hex')
const lines = readFileSync(process.argv[2], 'utf8').split('\n')
const events = lines.filter(s => s.startsWith('U6_EVENT ')).map(s => s.slice(9))
const once = pattern => {
  const matches = lines.map(s => s.match(pattern)).filter(Boolean)
  assert.equal(matches.length, 1)
  return matches[0][1]
}
const cid = once(/^U6 created=([a-f0-9]{64}) network=none tmpfs-only$/)
assert.equal(once(/^U6 retired=([a-f0-9]{64}) remaining=0$/), cid)
assert.equal(once(/^U6 events ([a-f0-9]{64})$/), hash(events.join('\n') + '\n'))
assert.equal(once(/^U6 source=([a-f0-9]{40}) tree=[a-f0-9]{40}$/), process.env.GITHUB_SHA)

const out = events.map(event => JSON.parse(event).Output ?? '').join('')
const fragments = out.split('\n').filter(line => line.includes('CARRY_BRIEF '))
assert.equal(fragments.length, out.split('CARRY_BRIEF ').length - 1)
const frame = / CARRY_BRIEF (\w+) (\d+) (\d+) (\d+) ([A-Za-z0-9+/]+={0,2})$/
const stages = ['writer', 'fresh', 'mixed', 'bounded', 'routines']
const backends = {}

function decode(stage) {
  const parts = []
  let expected, current = 0
  do {
    const [, name, pid, offset, length, payload] = fragments.shift().match(frame)
    assert.equal(name, stage)
    assert.match(pid, /^[1-9]\d{0,9}$/)
    backends[name] ??= pid
    assert.equal(pid, backends[name])
    expected ??= Number(length)
    assert.ok(expected <= 128 * 1024 && current < expected)
    assert.equal(String(expected), length)
    assert.equal(String(current), offset)
    const part = Buffer.from(payload, 'base64')
    assert.equal(part.toString('base64'), payload)
    assert.equal(part.length, Math.min(768, expected - current))
    current += part.length
    parts.push(part)
  } while (current < expected)
  const raw = new TextDecoder('utf-8', { fatal: true }).decode(Buffer.concat(parts))
  const plan = JSON.parse(raw)
  assert.equal(plan.method, 'pg_upgrade')
  assert.equal(plan.source.version_num, 180007)
  assert.equal(plan.target.major, 19)
  assert.equal(plan.settings.id, 'U6')
  return JSON.stringify(stage) + ':' + raw
}

const sample = '{' + stages.map(decode).join(',') + '}\n'
assert.equal(fragments.length, 0)
assert.equal(backends.writer, backends.routines)
assert.notEqual(backends.writer, backends.fresh)
assert.equal(backends.fresh, backends.mixed)
assert.equal(backends.fresh, backends.bounded)
const databases = Object.values(JSON.parse(sample)).map(plan => plan.database)
assert.equal(new Set(databases).size, 1)
assert.ok(databases[0]?.length)
writeFileSync('src/pages/UpgradeCarry.sample.json', sample, { flag: 'wx' })
console.log('CARRY_SAMPLE sha=' + hash(sample) + ' bytes=' + Buffer.byteLength(sample))
