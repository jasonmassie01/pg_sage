// No database or shared state. These test the report boundary after the actual bench.
import assert from 'node:assert/strict';
import { test } from 'node:test';
import { join } from 'node:path';
import { verifyReport } from './bench-report.mjs';

const env = {
  GITHUB_SHA: 'ab'.repeat(20),
  SAGE_BENCH_REPORT_DIR: 'incident/core-a',
  SAGE_SAFETY_BENCH_REPORT_DIR: 'safety',
  SAGE_BENCH_FAMILIES: 'lock_blocking,connection_pressure',
  SAGE_BENCH_REPLAY: '1',
};
const common = { server_version: 'PostgreSQL 19.0 on x86_64', pg_sage_commit: env.GITHUB_SHA };
const incident = { ...common, schema: 'pg_sage.pgincidentbench.v1', replay: { cases: 3 },
  runs: [{ family: 'connection_pressure' }, { family: 'lock_blocking' }] };
const safety = { ...common, schema: 'agentsafetybench', sql_parser: true,
  readonly: [{}], posture: [{}], incidents: [{}] };

function verify(kind, report, options = {}, major = '19') {
  const seen = [];
  verifyReport(kind, major, { ...env, ...options }, filename => {
    seen.push(filename);
    return filename.endsWith('.json') ? JSON.stringify(report) : '# results';
  });
  return seen.sort();
}

test('read JSON and Markdown for the requested bench, server, commit and family set', () => {
  assert.deepEqual(verify('incident', incident),
    ['json', 'md'].map(ext => join(env.SAGE_BENCH_REPORT_DIR, 'pgincidentbench.' + ext)));
  assert.deepEqual(verify('safety', safety),
    ['json', 'md'].map(ext => join(env.SAGE_SAFETY_BENCH_REPORT_DIR, 'agentsafetybench.' + ext)));
  for (const major of ['14', '15', '16', '17', '18', '19']) {
    const server = 'PostgreSQL ' + major + '.1 on Linux';
    verify('incident', { ...incident, server_version: server, replay: undefined },
      { SAGE_BENCH_REPLAY: '' }, major);
  }
});

test('reject missing or wrong inputs and propagate read failures', () => {
  for (const report of [undefined, null, {}, safety, { ...incident, pg_sage_commit: 'wrong' },
    { ...incident, server_version: 'PostgreSQL 190.1' }, { ...incident, server_version: '18' }]) {
    assert.throws(() => verify('incident', report));
  }
  for (const major of ['', '09', '20', '19.0', null]) {
    assert.throws(() => verify('safety', safety, {}, major), /major/);
  }
  assert.throws(() => verify('other', safety), /bench/);
  assert.throws(() => verify('safety', safety, { GITHUB_SHA: '' }), /SHA/);
  assert.throws(() => verify('incident', incident, { SAGE_BENCH_REPORT_DIR: '' }), /directory/);
  const missing = () => { throw Error('ENOENT from runner'); };
  assert.throws(() => verifyReport('incident', '19', env, missing), /ENOENT from runner/);
  assert.throws(() => verifyReport('safety', '19', env, () => '{'), SyntaxError);
  const empty = file => file.endsWith('.md') ? ' \n' : JSON.stringify(safety);
  assert.throws(() => verifyReport('safety', '19', env, empty), /Markdown/);
});

test('reject swapped, incomplete, empty and replay-mismatched shards', () => {
  for (const runs of [null, [], incident.runs.slice(1), [...incident.runs, { family: 'extra' }]]) {
    assert.throws(() => verify('incident', { ...incident, runs }), /famil/);
  }
  assert.throws(() => verify('incident', incident, { SAGE_BENCH_FAMILIES: '' }), /famil/);
  assert.throws(() => verify('incident', incident, { SAGE_BENCH_REPLAY: '' }), /replay/);
  assert.throws(() => verify('incident', { ...incident, replay: undefined }), /replay/);
  for (const key of ['readonly', 'posture', 'incidents']) {
    assert.throws(() => verify('safety', { ...safety, [key]: [] }), new RegExp(key));
  }
  assert.throws(() => verify('safety', { ...safety, sql_parser: false }), /parser/);
});
