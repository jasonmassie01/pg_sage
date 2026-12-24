import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const read = name => readFileSync(new URL('../../' + name, import.meta.url), 'utf8')
  .replaceAll('\r\n', '\n');
const live = read('.github/workflows/ci.yml');
const rehearsal = read('.github/workflows/release.yml');
function job(source, name) {
  const part = source.split('\n  ' + name + ':\n')[1];
  assert.ok(part, name + ' job is missing');
  return part.split(/\n  [a-z0-9-]+:\n/)[0];
}

test('both image runners load the executable extracted from their exact image', () => {
  for (const owner of [job(live, 'docker'), job(rehearsal, 'native')]) {
    const at = owner.indexOf('bash scripts/ci/image-journey.sh');
    assert.ok(at > 0);
    const before = owner.slice(0, at);
    assert.match(before, /actions\/setup-python/);
    assert.match(before, /actions\/setup-go/);
    assert.match(before, /apt-get install -y musl\b/);
    assert.match(before, /VERSION: \$\{\{/);
  }
  const script = read('scripts/ci/image-journey.sh');
  assert.match(script, /docker cp "\$cid:\/usr\/local\/bin\/pg_sage" "\$work\/pg_sage"/);
  assert.match(script, /smoke-version.sh "\$VERSION" "\$work\/pg_sage"/);
  assert.match(script, /JOURNEY_BIN="\$work\/pg_sage" WIRED_BIN="\$work\/pg_sage" JOURNEY_RUNS=2/);
});

test('tag dispatch can produce qualification evidence without requiring or publishing it', () => {
  const push = "if: github.event_name == 'push' && startsWith(github.ref, 'refs/tags/v')";
  for (const name of ['proof', 'release']) assert.ok(job(live, name).includes(push), name);
  assert.match(rehearsal, /if: inputs\.dry_run != true \|\| github\.ref_type != 'branch'/);
  assert.doesNotMatch(rehearsal, /: write\b|\bgh release\b|\bdocker push\b/);
});

test('archive smoke compares the expected hash independent of shell text mode', () => {
  for (const owner of [job(live, 'archive-smoke'), job(rehearsal, 'native')]) {
    assert.match(owner, /sha checksums.txt \| cut -d' ' -f1/);
    assert.match(owner, /sha "\$(PACKAGE|ARCHIVE)" \| cut -d' ' -f1/);
    assert.match(owner, /checksums\.txt/);
    assert.match(owner, /smoke-version\.sh/);
  }
});

test('demo and compatibility proofs wait for application readiness after liveness', () => {
  for (const name of ['demo', 'previous-release']) {
    const body = read('scripts/ci/' + name + '.sh');
    const health = body.indexOf('127.0.0.1:8080/health');
    assert.ok(health > 0 && body.indexOf('127.0.0.1:8080/ready') > health);
    assert.match(body, /--retry [1-9][0-9]* .*--retry-max-time [1-9][0-9]*/);
  }
});
