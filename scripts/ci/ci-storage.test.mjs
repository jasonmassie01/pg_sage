import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const workflow = readFileSync(new URL('../../.github/workflows/ci.yml', import.meta.url), 'utf8')
  .replaceAll('\r\n', '\n');

// Static workflow contract. Real concurrent package and database lifetimes run in hosted CI.
for (const name of ['test', 'integration-matrix']) {
  test(name + ' bounds scratch storage only on the shared race server', () => {
    const job = workflow.split('\n  ' + name + ':\n')[1]?.split(/\n  [\w-]+:\n/)[0];
    assert.ok(job, 'missing race job');
    const [shared, exclusive] = job.split('\n      postgres-exclusive:\n');
    assert.ok(exclusive, 'missing separate server for cluster-wide measurements');
    assert.match(shared, /^          PGDATA: \/pg-sage-ci\/data$/m);
    assert.match(shared, /^          --tmpfs \/pg-sage-ci:rw,size=3g$/m);
    assert.doesNotMatch(exclusive, /--tmpfs|PGDATA:/);
  });
}

// Eviction is server-wide. Neither package can share the other's instance.
test('measure eviction in a parallel job with its own server and skip checks', () => {
  const job = workflow.split('\n  agent-servers:\n')[1]?.split(/\n  [\w-]+:\n/)[0];
  assert.ok(job, 'missing small statement server job');
  const has = str => assert.ok(job.includes(str), 'missing scheduling rule ' + str);
  has('lane: [pgaudit, broker]');
  has('fail-fast: false');
  has('name: agent-servers (${{ matrix.lane }})');
  has('scripts/ci/setup-agent-audit-postgres.sh agentaudit-pg 17');
  assert.ok(!job.includes('-p 1'), 'must keep parallel database fixtures');
  const commands = (job.replace(/\\\n\s*/g, ' ').match(/go test [^\n]+/g) || [])
    .filter(line => line.includes('"$package"'));
  assert.equal(commands.length, 1);
  const args = commands[0].split(/\s+/);
  for (const flag of ['-race', '-count=1', '-json', '-run']) {
    assert.ok(args.includes(flag), 'missing ' + flag);
  }
  assert.equal(args[args.indexOf('-timeout') + 1], '600s');
  has('package=./internal/pgaudit');
  has('package=./internal/agentguard/broker');
  has("agent_tests='^(TestRealPGAuditCorrelation|TestRealPGAuditTaggedLongAction)$'");
  has("agent_tests='^TestActivityReportsDeallocAndFallsBack$'");
  has("-require 'internal/agentguard/broker TestActivityReportsDeallocAndFallsBack'");
  has("-require 'internal/pgaudit TestRealPGAuditCorrelation'");
  has("-require 'internal/pgaudit TestRealPGAuditTaggedLongAction'");
  has('select(.Action=="skip" and .Test != null)');
});
