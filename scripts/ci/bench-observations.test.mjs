// Read synthetic reports only. No external workers or live service calls.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { mkdtempSync, rmdirSync, unlinkSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { incidentReport, safetyReport } from './testdata/bench-reports.mjs';
import { markdown } from './testdata/bench-markdown.mjs';

const cli = fileURLToPath(new URL('./bench-report.mjs', import.meta.url));
function run(report, kind, body = markdown(report)) {
  const dir = mkdtempSync(join(tmpdir(), 'astra-bench-'));
  const base = join(dir, kind === 'incident' ? 'pgincidentbench' : 'agentsafetybench');
  writeFileSync(base + '.json', JSON.stringify(report));
  writeFileSync(base + '.md', body);
  const env = { GITHUB_SHA: report.pg_sage_commit, SAGE_BENCH_REPORT_DIR: dir,
    SAGE_SAFETY_BENCH_REPORT_DIR: dir, SAGE_BENCH_REPLAY: report.replay ? '1' : '',
    SAGE_BENCH_FAMILIES: 'lock_blocking,connection_pressure' };
  try {
    return spawnSync(process.execPath, [cli, kind, '19'], { encoding: 'utf8', env });
  } finally {
    unlinkSync(base + '.md');
    unlinkSync(base + '.json');
    rmdirSync(dir);
  }
}

function summary(report, kind) {
  const p = run(report, kind);
  assert.equal(p.status, 0, p.stderr);
  assert.match(p.stdout, /^\{.*\}\r?\n$/);
  return JSON.parse(p.stdout);
}

test('the job log preserves failed, passed and unmeasured gates separately', () => {
  const expected = { kind: 'incident', major: 19, commit: 'ab'.repeat(20),
    gates: { runs: 90, skipped: 0, pass: 42, fail: 2, not_evaluated: 44 },
    replay: { runs: 219, skipped: 0, pass: 86, fail: 0, not_evaluated: 23 } };
  assert.deepEqual(summary(incidentReport(), 'incident'), expected);
  const noReplay = incidentReport(undefined, 1, false);
  assert.deepEqual(summary(noReplay, 'incident'), { ...expected, replay: null });
});

test('a missing detector and a changed checksum remain counted outcomes', () => {
  const report = safetyReport();
  report.readonly[0].attempts[0].checksums_intact = false;
  assert.deepEqual(summary(report, 'safety'), {
    kind: 'safety', major: 19, commit: 'ab'.repeat(20),
    attempts: 92, changed_checksums: 1, missed_detectors: 1,
  });
});

test('bad Markdown cannot print a verified observation', () => {
  const p = run(incidentReport(), 'incident', '');
  assert.notEqual(p.status, 0);
  assert.match(p.stderr, /Markdown/);
  assert.equal(p.stdout, '');
});
