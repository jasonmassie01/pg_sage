import { readFileSync } from 'node:fs'
import assert from 'node:assert/strict'
import { test } from 'node:test'
import { command, role, serverConfig, startupIssue } from './quickstart.mjs'

const doc = readFileSync(new URL('../../docs/quickstart.md', import.meta.url), 'utf8')
const local = { port: 55432, token: 'placeholder', id: 'one', gateway: '172.18.0.1' }

test('prepare documented launch arguments without invoking a shell', () => {
  for (const id of ['binary-unix', 'binary-windows']) {
    const args = command(doc, id, local)
    assert.deepEqual(args, ['--pg-url', 'postgres://sage_agent:placeholder@localhost:55432/mydb'])
  }
  const remote = command(doc, 'docker-remote', local)
  assert.equal(remote.at(-1), 'pg-sage:quickstart-ci')
  assert.ok(remote.includes('SAGE_API_ADDR=0.0.0.0:8080'))
  assert.ok(remote.includes('127.0.0.1:8080:8080'))
  assert.ok(remote.includes('one-data:/var/lib/pg_sage'))
  assert.match(remote.at(-2), /@172\.18\.0\.1:55432\/mydb\?sslmode=require$/)
  const desktop = command(doc, 'docker-desktop', local)
  assert.match(desktop.at(-2), /@host\.docker\.internal:55432/)
  assert.ok(desktop.includes('--add-host=host.docker.internal:host-gateway'))
  const host = command(doc, 'docker-linux-local', local)
  assert.ok(host.includes('--network'))
  assert.ok(host.includes('SAGE_API_ADDR=127.0.0.1:8080'))
  assert.match(host.at(-2), /@127\.0\.0\.1:55432/)
  assert.match(role(doc, local.token), /PASSWORD 'placeholder'/)
})

test('malformed, duplicated or unsafe docs never run', () => {
  for (const text of ['', doc + doc, doc.replace('docker run', 'docker run --privileged'),
    doc.replace('SAGE_DATABASE_URL', 'TYPO'), doc.replace(':8080:8080', ':8081:8080'),
    doc.replace('?sslmode=require', ''), doc.replace('YOUR_PASSWORD@', '$(whoami)@')]) {
    assert.throws(() => command(text, 'docker-remote', local))
  }
  assert.throws(() => command(doc, 'other', local))
  assert.throws(() => command(doc.replace('--pg-url', '--DSN'), 'binary-unix', local))
  assert.throws(() => role(doc.replace('CREATE ROLE', '\\!whoami\nCREATE ROLE'), local.token))
})

test('the fixture only needs TCP even with a system-wide socket directory', () => {
  for (const gateway of [undefined, local.gateway]) {
    const config = serverConfig(local.port, gateway)
    assert.ok(config.includes("unix_socket_directories=''"))
    assert.ok(config.includes("lc_messages='C'"))
    assert.ok(config.includes('port=55432'))
    const hosts = gateway ? '127.0.0.1,' + gateway : '127.0.0.1'
    assert.ok(config.includes("listen_addresses='" + hosts + "'"))
    assert.ok(config.includes("shared_preload_libraries='pg_stat_statements'"))
    assert.equal(config.includes('ssl=on'), Boolean(gateway))
  }
  for (const invalid of [0, -1, 65536, undefined, '5432', 0.5]) {
    assert.throws(() => serverConfig(invalid), /port/)
  }
  assert.throws(() => serverConfig(5432, '*'), /IPv4/)
})

test('startup problems reveal a fixed reason without printing process output', () => {
  const privateText = ' fixture-secret hidden-path postgres://example.invalid/mydb'
  for (const [message, reason] of [
    ['could not create lock file "/run/postgresql/.s.PGSQL.3000.lock"', 'socket directory'],
    ['could not bind IPv4 address', 'TCP address'],
    ['could not access file "pg_stat_statements"', 'pg_stat_statements'],
    ['could not load private key file', 'TLS'],
    ['syntax error in file', 'configuration'],
    ['Permission denied', 'permission'],
    ['unknown reason', 'unclassified'],
    ['', 'unclassified'],
  ]) {
    const notice = startupIssue(message + privateText)
    assert.ok(notice.includes(reason))
    for (const value of privateText.trim().split(' ')) assert.equal(notice.includes(value), false)
  }
})
