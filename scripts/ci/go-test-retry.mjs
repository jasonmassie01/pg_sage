#!/usr/bin/env node
// Reruns the tests a failed `go test -json` run names, once, and tells a
// flaky test from a broken one. The suites measure a live PostgreSQL server
// (plans, statistics, timing), so a correct commit fails a full run about
// one time in three, on one test or another (the nightly runs of one
// unchanged commit, 2026-11-04 to 2026-12-10: 11 of 36 failed). A test that
// fails and then passes alone on the same servers is reported as flaky and
// does not fail the step; a test that fails twice does.
//
// The step stays red unless every failure is proven harmless. Nothing is
// rerun, and the exit status is 1, when:
//   - a failed package did not finish in order: a build failure, a panic, a
//     timeout, a fatal error or a test left running (the tests after it
//     never ran, so rerunning the named one would hide them);
//   - a failed test reported a data race (the race is the finding);
//   - more than --max-tests tests failed (that is a broken change, not a
//     flake);
//   - the report is not a clean go test -json stream, or names no failed
//     test.
// On the rerun a test must PASS: a skip or a missing result fails the step.
//
// A test listed in the quarantine file may fail without failing the step,
// under the same in-order rules. It is still reported on every run.
//
// Usage (from the module directory, after the first run wrote the report):
//   node ../scripts/ci/go-test-retry.mjs <report.json> [--label NAME]
//       [--packages FILE] [--quarantine FILE] [--max-tests N] -- <go test flags for the rerun>
// Exit status: 0 every failure was flaky or quarantined, 1 a real failure,
// 2 bad usage or an unreadable input.
import { appendFileSync, readFileSync } from 'node:fs';
import { spawnSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';

export const defaultMaxTests = 5;
const excerptLines = 60;
const keptLines = 200; // of each test's output; the excerpt needs the tail

// disorder matches output that shows the test binary did not run to its
// own orderly end, or that the failure is a data race.
const disorder = [
  [/^\s*test fixture cleanup failed:/m, 'a fixture cleanup failure'],
  [/^\s*signal:\s+\S+/m, 'an interrupted test binary'],
  [/^\s*exit status (?!1\s*$)\d+/m, 'an abnormal test exit'],
  [/test timed out after /, 'a timeout'],
  [/^\s*panic: /, 'a panic'],
  [/^fatal error: /, 'a fatal error'],
  [/WARNING: DATA RACE|race detected during execution of test/, 'a data race'],
];

function newPackage(started) {
  return { started, passed: false, failed: false, failedBuild: false, binaryFailLine: false,
    markers: new Set(), disorder: '', tests: new Map(), skipped: false,
    noTests: false, conflict: '' };
}

function testOf(pkg, name) {
  let t = pkg.tests.get(name);
  if (!t) {
    t = { started: false, action: '', output: [] };
    pkg.tests.set(name, t);
  }
  return t;
}

function observeOutput(pkg, ev) {
  const line = ev.Output ?? '';
  for (const label of line.match(/SKIP|TODO|PENDING/g) ?? []) pkg.markers.add(label);
  if (!ev.Test) {
    const result = line.match(/(?:^|\t)coverage: ([0-9]+(?:\.[0-9]+)?)% of statements/);
    if (result) pkg.coverage = Number(result[1]);
  }
  // A *_test.go file can contain helpers alone. Use Go's package summary,
  // since the warning by itself does not establish a completed result.
  if (!ev.Test && line.startsWith(`ok  \t${ev.Package}\t`)) {
    pkg.noTests = line.trimEnd().endsWith(' [no tests to run]');
  }
  if (line.trim() === 'FAIL') pkg.binaryFailLine = true;
  if (line.includes('[build failed]') || line.includes('[setup failed]')) pkg.failedBuild = true;
  for (const [pattern, what] of disorder) {
    if (!pkg.disorder && pattern.test(line)) pkg.disorder = what;
  }
  if (!ev.Test) return;
  const { output } = testOf(pkg, ev.Test);
  output.push(line);
  if (output.length > keptLines) output.shift();
}

// lines yields the lines of a string or a Buffer. A full suite's report is
// tens of megabytes, so a Buffer is read line by line and never becomes
// one string (V8 caps a string near 512 MB).
function* lines(input) {
  if (typeof input === 'string') {
    yield* input.split('\n');
    return;
  }
  let start = 0;
  while (start < input.length) {
    let end = input.indexOf(10, start);
    if (end < 0) end = input.length;
    yield input.toString('utf8', start, end);
    start = end + 1;
  }
}

const actions = new Set(['start', 'run', 'pause', 'cont', 'pass', 'bench', 'fail', 'output',
  'skip', 'build-output', 'build-fail']);

// parseStream reads a go test -json stream. A line that is not an event is
// counted as malformed, never skipped silently.
export function parseStream(input) {
  const packages = new Map();
  let malformed = 0;
  for (const raw of lines(input)) {
    if (raw.trim() === '') continue;
    let ev;
    try {
      ev = JSON.parse(raw);
    } catch (err) {
      if (!(err instanceof SyntaxError)) throw err;
      malformed += 1;
      continue;
    }
    if (!actions.has(ev?.Action) || (ev.Test != null && typeof ev.Test !== 'string') ||
        (ev.Action === 'output' && typeof ev.Output !== 'string')) {
      malformed += 1;
      continue;
    }
    if (ev.Action === 'build-output') continue;
    const name = ev.Action === 'build-fail' ? ev.ImportPath : ev.Package;
    if (!name || typeof name !== 'string') {
      malformed += 1;
      continue;
    }
    if (!packages.has(name)) packages.set(name, newPackage(ev.Action === 'start'));
    else if (ev.Action === 'start') packages.get(name).conflict = 'extra or late package start';
    observeEvent(packages.get(name), ev);
  }
  return { packages, malformed };
}

function observeEvent(pkg, ev) {
  if (pkg.passed || pkg.failed || pkg.skipped) pkg.conflict = 'events after package finished';
  if (ev.Action === 'start' && ev.Test) pkg.conflict = 'package start names a test';
  if (['run', 'pause', 'cont'].includes(ev.Action) && !ev.Test) pkg.conflict = 'missing test name';
  if (ev.Action === 'build-fail' || ev.FailedBuild) pkg.failedBuild = true;
  if (ev.Action === 'output') return observeOutput(pkg, ev);
  if (ev.Test) {
    if (ev.Test.includes('/')) {
      const parent = pkg.tests.get(topLevel(ev.Test));
      if (!parent?.started || parent.action) pkg.conflict = `${ev.Test} ran outside its parent`;
    }
    const t = testOf(pkg, ev.Test);
    if (t.action || (ev.Action === 'run' && t.started)) {
      pkg.conflict = `conflicting results for ${ev.Test}`;
    }
    if (ev.Action === 'run') t.started = true;
    if (['pass', 'fail', 'skip'].includes(ev.Action)) t.action = ev.Action;
  } else if (ev.Action === 'pass') pkg.passed = true;
  else if (ev.Action === 'skip') pkg.skipped = true;
  else if (ev.Action === 'fail') pkg.failed = true;
}

const topLevel = (name) => name.split('/')[0];

// Check every package. A second worker can stop halfway through a test
// while the first reports an ordinary failure.
function whyNotInOrder(pkg) {
  if (pkg.failedBuild) return 'the build failed';
  if (pkg.conflict) return pkg.conflict;
  if (pkg.failed && pkg.disorder) return `the output shows ${pkg.disorder}`;
  if (!pkg.passed && !pkg.skipped && !pkg.failed) return 'the package never finished';
  if (pkg.skipped && pkg.tests.size) return 'skipped a package with test events';
  for (const [name, t] of pkg.tests) {
    if (!t.started) return `${name} has no run event`;
    if (!t.action) return `${name} never finished`;
    if (t.action === 'fail' && pkg.tests.get(topLevel(name))?.action !== 'fail') {
      return `${name} failed without a parent failure`;
    }
    if (!pkg.failed && t.action === 'fail') return `${name} failed without a package failure`;
  }
  if (pkg.failed && !pkg.binaryFailLine) return 'the test binary did not print its own FAIL line';
  return '';
}

function failedTopLevel(pkg) {
  const names = [];
  for (const [name, t] of pkg.tests) {
    if (t.action === 'fail' && !name.includes('/')) names.push(name);
  }
  return names.sort();
}

// excerpt is the tail of a top-level test's output, subtests included.
function excerpt(pkg, test) {
  const lines = [];
  for (const [name, t] of pkg.tests) {
    if (topLevel(name) === test) lines.push(...t.output);
  }
  return lines.join('').split('\n').filter((l) => l !== '').slice(-excerptLines).join('\n');
}

function isQuarantined(quarantine, pkgPath, test) {
  return quarantine.some((q) => q.test === test &&
    (pkgPath === q.pkg || pkgPath.endsWith(`/${q.pkg}`)));
}

// go list and go test must select the same packages under the same tags.
// Under -cover a package without any test files can either pass or skip.
function checkInventory(packages, inventory) {
  if (typeof inventory !== 'string' || !inventory.trim()) return ['empty package inventory'];
  const expected = new Map();
  for (const line of inventory.trimEnd().split(/\r?\n/)) {
    const match = /^(\S+) (\d+) (\d+)$/.exec(line);
    if (!match) return ['invalid package inventory line'];
    const [, path, own, external] = match;
    if (expected.has(path)) return [`duplicate package in inventory: ${path}`];
    expected.set(path, own !== '0' || external !== '0');
  }
  const blocked = [];
  for (const [path, hasTests] of expected) {
    const pkg = packages.get(path);
    if (!pkg) blocked.push(`missing package: ${path}`);
    else if (!pkg.started) blocked.push(`${path}: missing package start`);
    else if (hasTests && pkg.skipped) blocked.push(`${path}: skipped package with test files`);
    else if (!hasTests && pkg.tests.size) blocked.push(`${path}: test absent from inventory`);
    else if (hasTests && pkg.passed && !pkg.tests.size && !pkg.noTests) {
      blocked.push(`${path}: no test run or explicit [no tests to run] package result`);
    }
  }
  for (const path of packages.keys()) {
    if (!expected.has(path)) blocked.push(`unexpected package: ${path}`);
  }
  return blocked;
}

// triage sorts the first run's failures into tests to rerun, quarantined
// failures and reasons the step must fail without a rerun.
export function triage(stream, options = {}) {
  const { maxTests = defaultMaxTests, quarantine = [], inventory, success = false } = options;
  const strict = success || inventory !== undefined;
  const blocked = strict ? checkInventory(stream.packages, inventory) : [];
  const out = { rerun: [], quarantined: [], blocked };
  if (stream.malformed > 0) {
    out.blocked.push(`${stream.malformed} lines of the report are not go test events`);
  }
  let count = 0;
  for (const [path, pkg] of [...stream.packages].sort(([a], [b]) => a.localeCompare(b))) {
    const why = whyNotInOrder(pkg);
    if (why) {
      out.blocked.push(`${path}: ${why}`);
      continue;
    }
    if (!pkg.failed) continue;
    if (success) {
      out.blocked.push(`${path}: package failed despite exit zero`);
      continue;
    }
    const failed = failedTopLevel(pkg);
    if (failed.length === 0) {
      out.blocked.push(`${path}: the package failed without naming a failed test`);
      continue;
    }
    const tests = [];
    for (const test of failed) {
      const entry = { pkg: path, test, excerpt: excerpt(pkg, test) };
      if (isQuarantined(quarantine, path, test)) out.quarantined.push(entry);
      else tests.push(entry);
    }
    count += tests.length;
    if (tests.length > 0) out.rerun.push({ pkg: path, tests });
  }
  if (count > maxTests) {
    out.blocked.push(`${count} tests failed, more than the ${maxTests} a rerun covers`);
  }
  if (!success && out.blocked.length === 0 && count === 0 && out.quarantined.length === 0) {
    out.blocked.push('the report names no failed test');
  }
  return out;
}

// judgeRerun reads one package's rerun: the package must not have failed
// and each wanted test must have passed (a skip is not a pass).
export function judgeRerun(stream, pkgPath, wanted, strict = false) {
  const pkg = stream.packages.get(pkgPath);
  const broken = stream.malformed > 0 || !pkg?.passed || pkg.failed || pkg.disorder ||
    (strict && (!pkg.started || stream.packages.size !== 1)) ||
    [...stream.packages.values()].some(p => whyNotInOrder(p) || p.failed);
  const passed = [];
  const failed = [];
  for (const test of wanted) {
    const action = pkg?.tests.get(test)?.action ?? '';
    if (action === 'pass' && !broken) passed.push(test);
    else failed.push({ test, action: action === 'pass' ? 'package failed' : action || 'no result' });
  }
  return { passed, failed };
}

// parseQuarantine reads "<package> <Test>" lines; # starts a comment.
export function parseQuarantine(text) {
  const entries = [];
  text.split('\n').forEach((raw, i) => {
    const fields = raw.replace(/#.*/, '').trim().split(/\s+/).filter((f) => f !== '');
    if (fields.length === 0) return;
    if (fields.length !== 2 || !/^(Test|Example|Fuzz)\w*$/.test(fields[1])) {
      throw new Error(`quarantine line ${i + 1}: want "<package> <TestName>", got ${raw.trim()}`);
    }
    entries.push({ pkg: fields[0].replace(/^\.\//, ''), test: fields[1] });
  });
  return entries;
}

export function parseArgs(argv) {
  const split = argv.indexOf('--');
  const own = split < 0 ? argv : argv.slice(0, split);
  const opts = { report: '', label: 'go test', quarantine: '', maxTests: defaultMaxTests,
    goFlags: split < 0 ? [] : argv.slice(split + 1) };
  for (let i = 0; i < own.length; i += 1) {
    const arg = own[i];
    if (['--label', '--quarantine', '--max-tests', '--packages'].includes(arg)) {
      const value = own[i + 1];
      if (value === undefined) throw new Error(`${arg} needs a value`);
      i += 1;
      if (arg === '--label') opts.label = value;
      if (arg === '--packages') opts.packages = value;
      if (arg === '--quarantine') opts.quarantine = value;
      if (arg === '--max-tests') {
        if (!/^[1-9]\d*$/.test(value)) throw new Error(`--max-tests ${value}: want a positive integer`);
        opts.maxTests = Number(value);
      }
    } else if (arg.startsWith('-') || opts.report) {
      throw new Error(`unexpected argument ${arg}`);
    } else {
      opts.report = arg;
    }
  }
  if (!opts.report) throw new Error('no report file named');
  return opts;
}

function goTestRerun(pkgPath, tests, goFlags) {
  const args = ['test', pkgPath, '-run', `^(${tests.join('|')})$`, '-count=1', '-json', ...goFlags];
  console.log(`rerun: go ${args.join(' ')}`);
  const res = spawnSync('go', args, { maxBuffer: 1 << 30, stdio: ['ignore', 'pipe', 'inherit'] });
  if (res.error) throw new Error(`cannot run go test: ${res.error.message}`);
  if (res.status !== 0) {
    const reason = res.signal ?? `exit ${res.status}`;
    const stream = parseStream(res.stdout);
    if (res.status !== 1 || !stream.packages.get(pkgPath)?.failed) {
      printOutput(res.stdout);
      throw new Error(`go test rerun for ${pkgPath} failed: ${reason}`);
    }
  }
  return res.stdout;
}

// printOutput writes a stream's test output in the order go test gave it.
function printOutput(text) {
  for (const raw of lines(text)) {
    try {
      const ev = JSON.parse(raw);
      if (ev?.Action === 'output' && typeof ev.Output === 'string') process.stdout.write(ev.Output);
    } catch (err) {
      if (!(err instanceof SyntaxError)) throw err;
      // parseStream counts the malformed line; nothing to print.
    }
  }
}

// retryFailures runs the triage and the reruns; rerun is injected by tests.
export function retryFailures(reportText, opts, rerun = goTestRerun) {
  const first = parseStream(reportText);
  const plan = triage(first, opts);
  const result = { flaky: [], quarantined: plan.quarantined, failed: [], blocked: plan.blocked };
  if (plan.blocked.length > 0) return result;
  for (const { pkg, tests } of plan.rerun) {
    const names = tests.map((t) => t.test);
    const text = rerun(pkg, names, opts.goFlags ?? []);
    printOutput(text);
    const stream = parseStream(text);
    const verdict = judgeRerun(stream, pkg, names, opts.inventory !== undefined);
    for (const [name, original] of first.packages.get(pkg).tests) {
      if (original.action !== 'fail' || !name.includes('/')) continue;
      const action = stream.packages.get(pkg)?.tests.get(name)?.action;
      if (action !== 'pass') {
        verdict.failed.push({ test: topLevel(name), action: `${name}: ${action || 'no result'}` });
      }
    }
    for (const t of tests) {
      const again = verdict.failed.find((f) => f.test === t.test);
      if (again) result.failed.push({ ...t, rerun: again.action });
      else result.flaky.push(t);
    }
  }
  return result;
}

function summaryMarkdown(label, result) {
  const rows = [
    ...result.failed.map((t) => ['failed twice', t]),
    ...result.flaky.map((t) => ['flaky (passed on the rerun)', t]),
    ...result.quarantined.map((t) => ['quarantined (not rerun)', t]),
  ];
  const lines = [`### ${label}: failed tests`, ''];
  for (const reason of result.blocked) lines.push(`- not rerun: ${reason}`);
  if (rows.length > 0) {
    lines.push('', '| Result | Package | Test |', '| --- | --- | --- |');
    for (const [what, t] of rows) lines.push(`| ${what} | \`${t.pkg}\` | \`${t.test}\` |`);
    for (const [, t] of rows) {
      lines.push('', `<details><summary>${t.test}: first failure, last lines</summary>`, '',
        '```', t.excerpt.replaceAll('```', "'''"), '```', '', '</details>');
    }
  }
  return `${lines.join('\n')}\n`;
}

function report(label, result) {
  for (const reason of result.blocked) console.log(`::error title=${label}::not rerun: ${reason}`);
  for (const t of result.failed) {
    console.log(`::error title=${label}: failed twice::${t.pkg} ${t.test} (rerun: ${t.rerun})`);
  }
  for (const t of result.flaky) {
    console.log(`::warning title=${label}: flaky test::${t.pkg} ${t.test} ` +
      'failed once and passed on the rerun');
  }
  for (const t of result.quarantined) {
    console.log(`::warning title=${label}: quarantined test failed::${t.pkg} ${t.test}`);
  }
  const file = process.env.GITHUB_STEP_SUMMARY;
  if (file) appendFileSync(file, summaryMarkdown(label, result));
}

function main(argv) {
  let opts;
  let reportText;
  try {
    opts = parseArgs(argv);
    reportText = readFileSync(opts.report);
    if (opts.packages !== undefined) opts.inventory = readFileSync(opts.packages, 'utf8');
    opts.quarantine = opts.quarantine
      ? parseQuarantine(readFileSync(opts.quarantine, 'utf8')) : [];
  } catch (error) {
    console.error(`go-test-retry: ${error.message}`);
    console.error('usage: go-test-retry.mjs <report.json> [--label NAME] ' +
      '[--packages FILE] [--quarantine FILE] [--max-tests N] -- <go test flags>');
    return 2;
  }
  let result;
  try {
    result = retryFailures(reportText, opts);
  } catch (error) {
    console.error(`go-test-retry: ${error.message}`);
    return 1;
  }
  report(opts.label, result);
  const ok = result.blocked.length === 0 && result.failed.length === 0;
  console.log(`go-test-retry: ${result.flaky.length} flaky, ${result.quarantined.length} ` +
    `quarantined, ${result.failed.length} failed twice, ${result.blocked.length} not rerun: ` +
    `${ok ? 'the step passes' : 'the step fails'}`);
  return ok ? 0 : 1;
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  process.exitCode = main(process.argv.slice(2));
}
