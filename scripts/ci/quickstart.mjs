// CI only. Run candidate binaries and images, never a downloaded release or a shell
// fragment from an edited guide. Only the candidate, fixture hosts, generated
// credentials, database port and temporary resource names may vary.
import { spawn, spawnSync } from 'node:child_process'
import { randomBytes } from 'node:crypto'
import { once } from 'node:events'
import { appendFileSync, chmodSync, mkdtempSync, readFileSync, writeFileSync } from 'node:fs'
import { createServer, isIPv4 } from 'node:net'
import { tmpdir } from 'node:os'
import { join, resolve } from 'node:path'
import { setTimeout as sleep } from 'node:timers/promises'
import { pathToFileURL } from 'node:url'

const windows = process.platform === 'win32'
const executable = resolve('sidecar', windows ? 'pg_sage.exe' : 'pg_sage')
const quote = String.fromCodePoint(96).repeat(3)
const password = () => randomBytes(24).toString('hex')

function block(doc, name) {
  const parts = doc.replaceAll('\r\n', '\n').split('<!-- test: ' + name + ' -->')
  if (parts.length !== 2) throw new Error('Missing or duplicate block ' + name)
  const [before, code, tail] = parts[1].split(quote)
  if (before.trim() || !tail || !code.includes('\n')) throw new Error('Bad fence ' + name)
  return code.slice(code.indexOf('\n') + 1).trim()
}

export function role(doc, token) {
  const sql = block(doc, 'role')
  const valid = /^(?:CREATE (?:ROLE|SCHEMA|EXTENSION)|GRANT) [a-zA-Z_ ']+;$/
  if (!sql.split('\n').every(line => valid.test(line)) || !sql.includes("'YOUR_PASSWORD'")) {
    throw new Error('Expected role setup SQL only')
  }
  return sql.replace('YOUR_PASSWORD', token)
}

const hosts = {
  'docker-remote': 'db.example.com', 'docker-desktop': 'host.docker.internal',
  'docker-linux-local': '127.0.0.1', 'binary-unix': 'localhost', 'binary-windows': 'localhost',
}

export function command(doc, name, { id, port, gateway, token }) {
  const line = block(doc, name).split('\n').at(-1)
  const tls = name === 'docker-remote' ? '?sslmode=require' : ''
  const dsn = 'postgres://sage_agent:YOUR_PASSWORD@' + hosts[name] + ':5432/mydb' + tls
  const next = dsn.replace('YOUR_PASSWORD', token).replace(':5432/', ':' + port + '/')
    .replace('db.example.com', gateway)
  if (name.startsWith('binary-')) {
    const exe = name === 'binary-windows' ? '.\\pg_sage\\pg_sage.exe' : './pg_sage/pg_sage'
    if (line !== exe + ' --pg-url "' + dsn + '"') throw new Error('Unexpected arguments ' + name)
    return [line.split(' ')[1], next]
  }
  const host = name === 'docker-linux-local'
  const image = 'ghcr.io/jasonmassie01/pg_sage:latest'
  const expected = 'docker run -d --name pg_sage --restart unless-stopped ' +
    (host ? '--network host' : '-p 127.0.0.1:8080:8080') +
    ' -v pg_sage_data:/var/lib/pg_sage -e SAGE_API_ADDR=' +
    (host ? '127.0.0.1' : '0.0.0.0') + ':8080 -e SAGE_DATABASE_URL="' + dsn + '" ' + image
  if (line !== expected) throw new Error('Unexpected Docker arguments ' + name)
  const args = line.replace('pg_sage_data:', id + '-data:').replace('--name pg_sage', '--name ' + id)
    .replace('"' + dsn + '"', next).replace(image, 'pg-sage:quickstart-ci').split(' ').slice(1)
  if (name === 'docker-desktop') args.splice(2, 0, '--add-host=host.docker.internal:host-gateway')
  return args
}

// Never forward child output or arguments. A failure could include credentials.
// The fixture sets C messages so a diagnosis can use a fixed, public vocabulary.
export function startupIssue(text) {
  if (/could not create lock file.*[.]s[.]PGSQL/.test(text)) return 'unusable socket directory'
  if (/could not bind|Address already in use/.test(text)) return 'TCP address unavailable'
  if (/could not (?:access|load) file .*pg_stat_statements/.test(text)) {
    return 'pg_stat_statements unavailable'
  }
  if (/could not load (?:private key|server certificate)/.test(text)) return 'TLS files rejected'
  if (/syntax error in file|configuration file .*contains errors/.test(text)) {
    return 'invalid PostgreSQL configuration'
  }
  if (/Permission denied/.test(text)) return 'filesystem permission denied'
  return 'unclassified PostgreSQL startup failure'
}

function startupDetail(log, child) {
  let server = ''
  try {
    server = readFileSync(log, 'utf8')
  } catch (err) {
    if (err.code !== 'ENOENT') return 'startup log unreadable'
  }
  return startupIssue([server, child.stderr, child.stdout].join('\n'))
}

function run(bin, args, { startLog, ...extra } = {}) {
  const child = spawnSync(bin, args, { encoding: 'utf8', timeout: 90000, ...extra })
  if (child.status !== 0) {
    const why = child.error?.code === 'ETIMEDOUT' ? 'timed out' :
      child.error?.code === 'ENOENT' ? 'not installed' : 'exited with status ' + child.status
    const detail = startLog ? ' (' + startupDetail(startLog, child) + ')' : ''
    throw new Error(bin + ' ' + why + detail)
  }
  return child.stdout?.trim() ?? ''
}

async function availablePort() {
  const server = createServer()
  server.listen(0, '127.0.0.1')
  await once(server, 'listening')
  const port = server.address().port
  server.close()
  await once(server, 'close')
  return port
}

function bridge() {
  const subnet = JSON.parse(run('docker', ['network', 'inspect', 'bridge']))[0].IPAM.Config[0]
  if (!isIPv4(subnet.Gateway) || !/^[0-9.]+\/[0-9]+$/.test(subnet.Subnet)) {
    throw new Error('Docker bridge needs a local IPv4 subnet')
  }
  return { gateway: subnet.Gateway, subnet: subnet.Subnet }
}

// All clients use TCP. A hosted user may have no write access to the
// distribution's default PostgreSQL socket directory.
export function serverConfig(port, gateway) {
  if (!Number.isInteger(port) || port < 1 || port > 65535) throw new Error('Invalid TCP port')
  if (gateway !== undefined && !isIPv4(gateway)) throw new Error('Expected an IPv4 gateway')
  const hosts = gateway ? '127.0.0.1,' + gateway : '127.0.0.1'
  return [
    'port=' + port,
    "listen_addresses='" + hosts + "'",
    "unix_socket_directories=''",
    "lc_messages='C'",
    "shared_preload_libraries='pg_stat_statements'",
    ...(gateway ? ['ssl=on'] : []),
  ]
}

function cluster(dir, port, network) {
  const data = join(dir, 'data')
  const secret = join(dir, 'pw')
  const pass = password()
  writeFileSync(secret, pass + '\n', { mode: 0o600 })
  run('initdb', ['-D', data, '--username=postgres', '--auth=scram-sha-256', '--pwfile=' + secret])
  const config = serverConfig(port, network?.gateway)
  if (network) {
    run('openssl', ['req', '-new', '-x509', '-newkey', 'rsa:2048', '-nodes', '-days', '1',
      '-subj', '/CN=local.test', '-keyout', 'server.key', '-out', 'server.crt'], { cwd: data })
    chmodSync(join(data, 'server.key'), 0o600)
    appendFileSync(join(data, 'pg_hba.conf'),
      '\nhostssl mydb sage_agent ' + network.subnet + ' scram-sha-256\n')
  }
  appendFileSync(join(data, 'postgresql.conf'), '\n' + config.join('\n') + '\n')
  // On Windows the server can inherit pg_ctl's pipes, so spawnSync waits
  // for the full timeout even after startup. pg_ctl -l keeps the server log.
  const startLog = join(dir, 'pg.log')
  run('pg_ctl', ['-w', '-D', data, '-l', startLog, 'start'], { startLog, stdio: 'ignore' })
  return {
    env: { ...process.env, PGHOST: '127.0.0.1', PGPORT: String(port), PGUSER: 'postgres',
      PGPASSWORD: pass, PGDATABASE: 'mydb' },
    stop: () => run('pg_ctl', ['-w', '-D', data, 'stop', '-m', 'fast']),
  }
}

function install(env, sql, cloud) {
  run('createdb', ['mydb'], { env: { ...env, PGDATABASE: 'postgres' } })
  const psql = input => run('psql', ['-X', '-v', 'ON_ERROR_STOP=1'], { env, input })
  if (cloud) {
    psql("CREATE ROLE limited_admin CREATEROLE LOGIN PASSWORD '" + env.PGPASSWORD + "';\n" +
      'GRANT CREATE ON DATABASE mydb TO limited_admin;\n' +
      'GRANT pg_monitor, pg_read_all_data TO limited_admin WITH ADMIN OPTION;\n' +
      'CREATE EXTENSION pg_stat_statements;')
    env.PGUSER = 'limited_admin'
  }
  psql(sql)
  psql(sql.slice(sql.indexOf(';') + 1))
}

export function requireUninterrupted(status) {
  if (status !== 'true 0') throw new Error('Quickstart container exited or restarted')
}

export async function ready(request = fetch, pause = sleep) {
  for (let n = 0; n < 90; n++) {
    try {
      const res = await request('http://127.0.0.1:8080/ready', { signal: AbortSignal.timeout(1500) })
      if (res.ok) return
    } catch (err) {
      // Docker can accept on the published port before the application binds
      // inside the container. A closed socket still consumes one attempt.
      const transient = ['ECONNREFUSED', 'ECONNRESET', 'UND_ERR_SOCKET']
      if (!transient.includes(err.cause?.code) && err.name !== 'TimeoutError') throw err
    }
    await pause(1000)
  }
  throw new Error('The documented launch never became ready on 127.0.0.1:8080')
}

async function launch(args, dir, container, id) {
  if (container) {
    run('docker', args)
    return () => {
      run('docker', ['rm', '-f', id])
      run('docker', ['volume', 'rm', id + '-data'])
    }
  }
  const child = spawn(executable, args, {
    stdio: 'ignore', cwd: dir, env: { ...process.env, SAGE_DATA_DIR: dir },
  })
  await once(child, 'spawn')
  return async () => {
    if (child.exitCode !== null || child.signalCode) throw new Error('Quickstart exited early')
    const ended = once(child, 'exit')
    child.kill('SIGTERM')
    await ended
  }
}

async function exercise(name, doc) {
  const container = name.startsWith('docker-')
  const network = container ? bridge() : null
  const dir = mkdtempSync(join(tmpdir(), 'pg-sage-quickstart-'))
  const port = await availablePort()
  const id = 'quickstart-' + password().slice(0, 12)
  const token = password()
  const args = command(doc, name, { port, id, token, gateway: network?.gateway })
  const db = cluster(dir, port, network)
  try {
    install(db.env, role(doc, token), name === 'docker-remote')
    const stop = await launch(args, dir, container, id)
    try {
      await ready()
      if (container) {
        const format = '{{.State.Running}} {{.RestartCount}}'
        requireUninterrupted(run('docker', ['inspect', '--format', format, id]))
      }
      run('pg_dump', ['--schema-only', '--file', join(dir, 'public.sql')], { env: db.env })
      const n = run('psql', ['-XAtc', "SELECT count(*) FROM pg_tables WHERE schemaname='sage'"],
        { env: db.env })
      if (!(Number(n) > 0)) throw new Error('The candidate never initialized the fixture database')
    } finally {
      await stop()
    }
  } finally {
    db.stop()
  }
}

if (process.argv[1] && pathToFileURL(process.argv[1]).href === import.meta.url) {
  if (process.env.GITHUB_ACTIONS !== 'true') throw new Error('Use a disposable hosted runner')
  const guide = readFileSync('docs/quickstart.md', 'utf8')
  const names = [windows ? 'binary-windows' : 'binary-unix']
  if (process.platform === 'linux') names.push('docker-remote', 'docker-desktop', 'docker-linux-local')
  for (const name of names) {
    console.log('Starting marked example ' + name)
    await exercise(name, guide)
  }
}
