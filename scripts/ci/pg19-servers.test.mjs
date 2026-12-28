// No Docker, network, PostgreSQL or ambient credentials. Exercise the real lifecycle
// against a command recorder, including Docker's cidfile and iidfile behavior.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { mkdtempSync, readFileSync, writeFileSync, unlinkSync, rmdirSync } from 'node:fs';
import { basename, dirname, join } from 'node:path';
import { start, stop } from './pg19/servers.mjs';

const image = 'sha256:' + 'a'.repeat(64);
const first = '1'.repeat(64);
const second = '2'.repeat(64);
const url = port => 'postgres://postgres:postgres@127.0.0.1:' + port + '/postgres?sslmode=disable';
const owner = 'org.pg-sage.ci.pair';
const value = (argv, flag) => argv[argv.indexOf(flag) + 1];

function fixture(t, fault = {}) {
  const dir = mkdtempSync(join(process.cwd(), 'pg19-test-'));
  const env = { GITHUB_ACTIONS: 'true', RUNNER_ENVIRONMENT: 'github-hosted', RUNNER_TEMP: dir,
    GITHUB_OUTPUT: join(dir, 'output'), GITHUB_SHA: 'a'.repeat(40),
    SAGE_TEST_DATABASE_URL: url(5432), SAGE_TEST_EXCLUSIVE_URL: url(5433) };
  writeFileSync(env.GITHUB_OUTPUT, '');
  t.after(() => {
    unlinkSync(env.GITHUB_OUTPUT);
    rmdirSync(dir);
  });
  const calls = [];
  const run = (file, args) => {
    const command = file + ' ' + args[0];
    calls.push([command, ...args.slice(1)]);
    if (fault.interrupt?.(command, args)) throw Error('injected ' + command);
    if (command === 'docker build') {
      writeFileSync(value(args, '--iidfile'), image);
    } else if (command === 'docker create') {
      const cid = args.includes('127.0.0.1:5432:5432') ? first : second;
      writeFileSync(value(args, '--cidfile'), cid);
    } else if (command === 'docker port') {
      return '127.0.0.1:' + (args[1] === first || fault.wrongPort ? 5432 : 5433);
    } else if (command === 'docker inspect') {
      const id = args.at(-1);
      return fault.foreign === id ? 'foreign' : pairName(env);
    } else if (command === 'docker exec') {
      const id = args[1] === first || fault.sameCluster ? '7781' : '7782';
      return [fault.available ?? '1.0.0', fault.installed ?? '1.0.0',
        fault.archive ?? 'off', id].join('|');
    } else if (!['docker start', 'docker rm', 'docker rmi',
      'bash scripts/ci/verify-test-postgres.sh'].includes(command)) {
      throw Error('unexpected command ' + command);
    }
    return '';
  };
  const ops = { run, pause: () => {}, checkPort: fault.checkPort ?? (() => {}) };
  return { calls, env, ops, matching: cmd => calls.filter(c => c[0] === cmd) };
}

function pairName(env) {
  const output = readFileSync(env.GITHUB_OUTPUT, 'utf8');
  assert.match(output, /^pair=pg19-[A-Za-z0-9]{6}\n$/);
  return output.trim().slice(5);
}

function finish(f) {
  return stop({ ...f.env, PG19_PAIR: pairName(f.env) }, f.ops);
}

test('two fresh loopback endpoints use only the verified local image and recorded IDs', async t => {
  const f = fixture(t);
  await start(f.env, f.ops);
  const pair = pairName(f.env);
  assert.equal(f.matching('docker build').length, 1);
  const build = f.matching('docker build')[0];
  for (const arg of ['--pull', '--load', '--progress=plain', 'scripts/ci/pg19/Dockerfile',
    'org.opencontainers.image.revision=' + f.env.GITHUB_SHA, owner + '=' + pair]) {
    assert.ok(build.includes(arg), arg);
  }
  assert.equal(build.at(-1), 'scripts/ci/images');
  assert.doesNotMatch(build.join(' '), /--push|--cache|--output|--tag|--build-arg/);
  const creates = f.matching('docker create');
  assert.equal(creates.length, 2);
  for (const [i, id] of [first, second].entries()) {
    const args = creates[i];
    assert.ok(args.includes('127.0.0.1:' + (5432 + i) + ':5432'));
    assert.ok(args.includes('--pull=never'));
    assert.ok(args.includes(owner + '=' + pair));
    assert.equal(args.at(-1), image);
    assert.equal(basename(dirname(value(args, '--cidfile'))), pair);
    assert.equal(f.matching('docker start')[i][1], id);
    assert.deepEqual(f.matching('bash scripts/ci/verify-test-postgres.sh')[i].slice(1), [id, '19']);
    const sql = f.matching('docker exec')[i];
    assert.equal(sql[1], id);
    assert.match(sql.join(' '), /BEGIN.*CREATE EXTENSION vector.*ROLLBACK/s);
    assert.match(sql.join(' '), /pg_available_extensions.*pg_extension/s);
    assert.match(sql.join(' '), /pg_control_system/);
  }
  assert.notEqual(value(creates[0], '--name'), value(creates[1], '--name'));
  assert.equal(f.matching('docker rm').length, 0);
  finish(f);
  finish(f);
  assert.deepEqual(f.matching('docker rm').map(a => a.slice(1)).sort(),
    [['-fv', first], ['-fv', second]]);
  assert.deepEqual(f.matching('docker rmi'), [['docker rmi', image]]);
});

test('empty, foreign or unsafe requests fail before invoking a command', async t => {
  const f = fixture(t);
  for (const change of [{ RUNNER_ENVIRONMENT: 'self-hosted' }, { GITHUB_ACTIONS: '' },
    { RUNNER_TEMP: '' }, { GITHUB_SHA: '' }, { SAGE_TEST_DATABASE_URL: '' },
    { SAGE_TEST_EXCLUSIVE_URL: url(5432) }]) {
    await assert.rejects(start({ ...f.env, ...change }, f.ops), /runner|environment|URL|SHA/i);
  }
  for (const pair of ['', undefined, '../foreign', 'pg19-wrong!', '/tmp/pg19-abcdef']) {
    assert.throws(() => stop({ ...f.env, PG19_PAIR: pair }, f.ops), /pair/);
  }
  assert.deepEqual(f.calls, []);
});

test('occupied second port prevents a build or connection to an ambient server', async t => {
  const ports = [];
  const f = fixture(t, { checkPort(port) {
    ports.push(port);
    if (port === 5433) throw Error('EADDRINUSE');
  } });
  await assert.rejects(start(f.env, f.ops), /EADDRINUSE/);
  assert.deepEqual(ports, [5432, 5433]);
  assert.deepEqual(f.calls, []);
});

test('the build retries transient failure but never falls back to another image', async t => {
  let attempts = 0;
  const f = fixture(t, { interrupt: cmd => cmd === 'docker build' && ++attempts < 3 });
  await start(f.env, f.ops);
  finish(f);
  assert.equal(attempts, 3);
  const broken = fixture(t, { interrupt: cmd => cmd === 'docker build' });
  await assert.rejects(start(broken.env, broken.ops), /injected docker build/);
  assert.equal(broken.matching('docker build').length, 3);
  assert.equal(broken.matching('docker create').length, 0);
});

test('incomplete startup and cancellation reclaim every recorded container', async t => {
  for (const [fault, count, message] of [
    [{ wrongPort: true }, 2, /port|endpoint/],
    [{ sameCluster: true }, 2, /cluster/],
    [{ installed: '0.8.2' }, 1, /vector/],
    [{ available: '' }, 1, /vector/],
    [{ archive: 'on' }, 1, /archive/],
    [{ interrupt: cmd => cmd.startsWith('bash ') }, 1, /injected bash/],
    [{ interrupt: (cmd, a) => cmd === 'docker start' && a[1] === second }, 2, /injected/],
    [{ interrupt: (cmd, a) => cmd === 'docker create' &&
      a.includes('127.0.0.1:5433:5432') }, 1, /injected/],
  ]) {
    const f = fixture(t, fault);
    await assert.rejects(start(f.env, f.ops), message);
    finish(f);
    assert.equal(f.matching('docker rm').length, count);
    assert.equal(f.matching('docker rmi').length, 1);
  }
});

test('a failed cleanup cannot remove foreign containers or mask the other cleanup', async t => {
  for (const cause of ['foreign', 'failure']) {
    const fault = { foreign: cause === 'foreign' ? second : '',
      interrupt: (cmd, a) => cause === 'failure' && cmd === 'docker rm' && a.at(-1) === second };
    const f = fixture(t, fault);
    await start(f.env, f.ops);
    assert.throws(() => finish(f), /cleanup|ownership|foreign|injected/);
    assert.ok(f.matching('docker rm').some(c => c.at(-1) === first));
    if (cause === 'foreign') assert.ok(!f.matching('docker rm').some(c => c.at(-1) === second));
    fault.foreign = '';
    fault.interrupt = undefined;
    finish(f);
    assert.equal(f.matching('docker rm').filter(c => c.at(-1) === first).length, 1);
  }
});

test('concurrent runner states have unique, isolated names', async t => {
  const pairs = [fixture(t), fixture(t)];
  await Promise.all(pairs.map(f => start(f.env, f.ops)));
  assert.notEqual(pairName(pairs[0].env), pairName(pairs[1].env));
  finish(pairs[0]);
  assert.deepEqual(pairs[1].matching('docker rm'), []);
  finish(pairs[1]);
});
