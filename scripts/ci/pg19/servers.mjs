// Hosted runners only. Keep the image and both PostgreSQL data directories on this VM.
import { execFileSync } from 'node:child_process';
import {
  appendFileSync, existsSync, lstatSync, mkdtempSync, readFileSync, rmdirSync, unlinkSync,
} from 'node:fs';
import { createServer } from 'node:net';
import { basename, isAbsolute, join } from 'node:path';
import { setTimeout as pause } from 'node:timers/promises';
import { fileURLToPath } from 'node:url';

const ports = [5432, 5433];
const owner = 'org.pg-sage.ci.pair';
const ciURL = port =>
  'postgres://postgres:postgres@127.0.0.1:' + port + '/postgres?sslmode=disable';

function hosted(env) {
  if (env.GITHUB_ACTIONS !== 'true' || env.RUNNER_ENVIRONMENT !== 'github-hosted' ||
      !env.RUNNER_TEMP || !isAbsolute(env.RUNNER_TEMP)) {
    throw Error('Requires a fresh hosted Actions runner environment');
  }
}

function checkPort(port) {
  return new Promise((resolve, reject) => {
    const socket = createServer();
    socket.once('error', reject);
    socket.listen(port, '127.0.0.1', () => socket.close(resolve));
  });
}

function run(file, args, timeout = 60000, verbose = false) {
  const result = execFileSync(file, args, { encoding: 'utf8', timeout,
    stdio: ['ignore', verbose ? 'inherit' : 'pipe', 'inherit'] });
  return result?.trim() ?? '';
}

function readID(path, image = false) {
  const id = readFileSync(path, 'utf8').trim();
  const format = image ? /^sha256:[a-f0-9]{64}$/ : /^[a-f0-9]{64}$/;
  if (!format.test(id)) throw Error('Invalid Docker ID in ' + path);
  return id;
}

async function build(dir, sha, ops) {
  const out = join(dir, 'image');
  const args = ['build', '--pull', '--load', '--progress=plain', '--iidfile', out,
    '--label', 'org.opencontainers.image.revision=' + sha, '--label', owner + '=' + basename(dir),
    '-f', 'scripts/ci/pg19/Dockerfile', 'scripts/ci/images'];
  for (let attempt = 1; ; attempt++) {
    try {
      ops.run('docker', args, 180000, true);
      break;
    } catch (error) {
      if (attempt >= 3 || existsSync(out) || error.signal) throw error;
      console.warn('PG19 image build failed on attempt ' + attempt + ', retrying locally');
      await ops.pause(attempt * 5000);
    }
  }
  const image = readID(out, true);
  console.log('Runner-local test image ' + image + ' built for ' + sha);
  return image;
}

function launch(dir, image, port, ops) {
  const pair = basename(dir);
  const out = join(dir, String(port));
  const bind = '127.0.0.1:' + port;
  // Each container gets its own anonymous data volume. Only rm -v of this ID can remove it.
  ops.run('docker', ['create', '--pull=never', '--cidfile', out, '--name',
    'astra-' + pair + '-' + port, '--label', owner + '=' + pair, '-p', bind + ':5432',
    '-e', 'POSTGRES_PASSWORD=postgres', image]);
  const id = readID(out);
  ops.run('docker', ['start', id]);
  if (ops.run('docker', ['port', id, '5432/tcp']) !== bind) {
    throw Error('Unexpected PostgreSQL port mapping for endpoint ' + bind);
  }
  ops.run('bash', ['scripts/ci/verify-test-postgres.sh', id, '19'], 140000, true);
  const sql = readFileSync(new URL('./vector.sql', import.meta.url), 'utf8');
  const stamp = ops.run('docker', ['exec', id, 'psql', '-U', 'postgres', '-d', 'postgres',
    '-v', 'ON_ERROR_STOP=1', '-qAtX', '-c', sql]);
  if (!/^1\.0\.0\|1\.0\.0\|off\|[0-9]+$/.test(stamp)) {
    throw Error('Expected vector 1.0.0 and archive_mode off at ' + bind + ', got ' + stamp);
  }
  console.log('Verified vector 1.0.0 on ' + bind + ' in ' + id);
  return stamp;
}

export async function start(env, ops) {
  hosted(env);
  if (!/^[a-f0-9]{40}$/.test(env.GITHUB_SHA) || !env.GITHUB_OUTPUT) {
    throw Error('Missing source SHA or Actions output file');
  }
  if (env.SAGE_TEST_DATABASE_URL !== ciURL(5432) || env.SAGE_TEST_EXCLUSIVE_URL !== ciURL(5433)) {
    throw Error('Test URLs must target the runner-local PostgreSQL pair');
  }
  for (const port of ports) await ops.checkPort(port);
  const dir = mkdtempSync(join(env.RUNNER_TEMP, 'pg19-'));
  const pair = basename(dir);
  try {
    appendFileSync(env.GITHUB_OUTPUT, 'pair=' + pair + '\n');
    const image = await build(dir, env.GITHUB_SHA, ops);
    const clusters = ports.map(port => launch(dir, image, port, ops));
    if (clusters[0] === clusters[1]) throw Error('Exclusive server shares the test cluster');
  } catch (error) {
    try {
      stop({ ...env, PG19_PAIR: pair }, ops);
    } catch (cleanup) {
      throw new AggregateError([error, cleanup], 'Startup and cleanup both failed');
    }
    throw error;
  }
}

function removeOwned(dir, key, ops) {
  const path = join(dir, key);
  if (!existsSync(path)) return;
  const image = key === 'image';
  const id = readID(path, image);
  const format = '{{index .Config.Labels "' + owner + '"}}';
  const type = image ? 'image' : 'container';
  const actual = ops.run('docker', ['inspect', '--type', type, '--format', format, id]);
  if (actual !== basename(dir)) throw Error('Refusing cleanup of foreign ' + type + ' ' + id);
  ops.run('docker', image ? ['rmi', id] : ['rm', '-fv', id]);
  unlinkSync(path);
}

export function stop(env, ops) {
  hosted(env);
  if (!/^pg19-[A-Za-z0-9]{6}$/.test(env.PG19_PAIR)) throw Error('Invalid PG19 pair name');
  const dir = join(env.RUNNER_TEMP, env.PG19_PAIR);
  if (!existsSync(dir)) return;
  if (!lstatSync(dir).isDirectory()) throw Error('Invalid pair directory');
  const failures = [];
  for (const port of ports) {
    try {
      removeOwned(dir, String(port), ops);
    } catch (error) {
      failures.push(error);
    }
  }
  if (failures.length) throw new AggregateError(failures, 'PostgreSQL cleanup incomplete');
  removeOwned(dir, 'image', ops);
  rmdirSync(dir);
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  const ops = { run, pause, checkPort };
  if (process.argv[2] === 'start') await start(process.env, ops);
  else if (process.argv[2] === 'stop') stop(process.env, ops);
  else throw Error('Expected start or stop');
}
