// Invoked from sidecar. Named split tests have one owner, with one complementary
// -skip invocation per split package for examples and all unlisted tests.
import { execFileSync, spawnSync } from 'node:child_process';
import { appendFileSync, closeSync, openSync, readFileSync, writeFileSync } from 'node:fs';
import { createReadStream } from 'node:fs';
import { createInterface } from 'node:readline';
import { fileURLToPath } from 'node:url';
import { parseArgs } from 'node:util';

// Keep the production-cost login timing check free of competing package builds and tests.
const authPackage = 'github.com/pg-sage/sidecar/internal/auth';
const seconds = n => Number.isFinite(n) && n > 0 ? n : 10;
const key = x => x.pkg + (x.name || '');
const byCost = (a, b) => b.seconds - a.seconds || key(a).localeCompare(key(b), 'en');

export function plan(packages, split, weights, count) {
  if (!packages.length || !Number.isSafeInteger(count) || count < 1 || count > 64) {
    throw Error('invalid package list or shard count');
  }
  const shards = Array.from({ length: count }, () => ({ seconds: 0, tasks: [] }));
  const tasks = [];
  for (const pkg of new Set(packages)) {
    const weight = weights[pkg];
    const elapsed = seconds(weight?.seconds ?? weight);
    const skip = pkg in split ? [...new Set(split[pkg])].sort() : null;
    if (skip && (!skip.length || skip.some(t => !/^Test[\p{L}\p{N}_]*$/u.test(t)))) {
      throw Error('invalid test names in ' + pkg);
    }
    if (!skip || pkg === authPackage) {
      tasks.push({ pkg, seconds: elapsed });
      continue;
    }
    let named = 0;
    for (const name of skip) {
      const cost = seconds(weight?.tests?.[name]);
      tasks.push({ pkg, name, seconds: cost });
      named += cost;
    }
    tasks.push({ pkg, skip, seconds: Math.max(1, elapsed - named) });
  }
  for (const task of tasks.sort(byCost)) {
    const owner = shards.reduce((a, b) => b.seconds < a.seconds ? b : a);
    owner.tasks.push(task);
    owner.seconds += task.seconds;
  }
  return shards;
}

export function commands(shard) {
  const common = ['test', '-count=1', '-cover', '-json', '-tags=integration', '-timeout=2400s'];
  const select = names => '^(' + names.join('|') + ')$';
  const out = [];
  const plain = [];
  const split = new Map();
  for (const task of shard.tasks) {
    if (!task.skip && !task.name) {
      if (task.pkg === authPackage) out.push([...common, task.pkg]);
      else plain.push(task.pkg);
      continue;
    }
    if (!split.has(task.pkg)) split.set(task.pkg, { run: [] });
    const group = split.get(task.pkg);
    if (task.name) group.run.push(task.name);
    if (task.skip) group.skip = task.skip;
  }
  if (plain.length) out.push([...common, ...plain]);
  for (const [pkg, group] of split) {
    if (!group.skip) out.push([...common, '-run', select(group.run), pkg]);
    else {
      const here = new Set(group.run);
      const omit = group.skip.filter(name => !here.has(name));
      out.push(omit.length ? [...common, '-skip', select(omit), pkg] : [...common, pkg]);
    }
  }
  return out;
}

function accumulate(weights, row) {
  if (!['pass', 'fail'].includes(row.Action) || !row.Package || row.Test?.includes('/')) return;
  const pkg = weights[row.Package] ??= { seconds: 0, tests: {} };
  if (row.Test) pkg.tests[row.Test] = row.Elapsed;
  else pkg.seconds += row.Elapsed;
}

export function summarize(rows) {
  const weights = {};
  for (const row of rows) accumulate(weights, row);
  return weights;
}

async function report(path, index, elapsed) {
  const weights = {};
  const lines = createInterface({ input: createReadStream(path), crlfDelay: Infinity });
  for await (const line of lines) {
    const row = JSON.parse(line);
    if (row.Action === 'output') process.stdout.write(row.Output);
    accumulate(weights, row);
  }
  const tests = Object.entries(weights).flatMap(([pkg, { tests }]) =>
    Object.entries(tests).map(([name, seconds]) => ({ pkg, name, seconds })));
  const top = tests.sort(byCost).slice(0, 10).map(t => '- ' + t.seconds + 's ' + t.pkg + '.' + t.name);
  const summary = ['### Go shard ' + index + ' in ' + elapsed + 's', ...top, ''].join('\n');
  if (process.env.GITHUB_STEP_SUMMARY) appendFileSync(process.env.GITHUB_STEP_SUMMARY, summary);
  else console.log(summary);
  writeFileSync('weights-' + index + '.json', JSON.stringify(weights));
}

async function main() {
  const { values } = parseArgs({ options: {
    shards: { type: 'string' }, index: { type: 'string' }, run: { type: 'boolean' },
  } });
  const count = Number(values.shards);
  const index = Number(values.index);
  if (!Number.isInteger(index) || index < 1 || index > count) throw Error('invalid shard index');
  const weights = JSON.parse(readFileSync('.test-weights.json', 'utf8'));
  const lines = args => execFileSync('go', args, { encoding: 'utf8' }).trim().split(/\r?\n/);
  const packages = lines(['list', '-tags=integration', './...']).filter(Boolean);
  const split = {};
  for (const pkg of packages.filter(p => weights[p]?.seconds > 120)) {
    split[pkg] = lines(['test', '-count=1', '-tags=integration', '-list', '^Test', pkg])
      .filter(t => /^Test[\p{L}\p{N}_]*$/u.test(t));
  }
  const shard = plan(packages, split, weights, count)[index - 1];
  const path = 'go-shard-' + index + '.json';
  const start = Date.now();
  const fd = values.run && openSync(path, 'w');
  let failed = false;
  try {
    for (const args of commands(shard)) {
      console.log(['go', ...args.map(a => a.includes('|') || a.startsWith('^') ? "'" + a + "'" : a)]
        .join(' '));
      if (!values.run) continue;
      const result = spawnSync('go', args, { stdio: ['ignore', fd, 'inherit'] });
      if (result.error) throw result.error;
      if (result.status !== 0) failed = true;
    }
  } finally {
    if (values.run) closeSync(fd);
  }
  if (values.run) await report(path, index, Math.ceil((Date.now() - start) / 1000));
  if (failed) process.exitCode = 1;
}

if (process.argv[1] === fileURLToPath(import.meta.url)) await main();
