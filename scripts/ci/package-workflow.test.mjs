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

test('manual branch rehearsals exercise the native targets without publish access', () => {
  const entry = job(live, 'archive-rehearsal');
  assert.match(entry, /github\.event_name == 'workflow_dispatch' && inputs\.release_rehearsal/);
  assert.match(entry, /&&\s+github\.ref_type == 'branch'/);
  assert.match(entry, /uses: \.\/\.github\/workflows\/release\.yml/);
  assert.match(entry, /dry_run: true/);
  assert.doesNotMatch(entry, /: write\b|secrets:/);
  assert.match(rehearsal, /workflow_call:\n    inputs:\n      dry_run:\n        type: boolean/);
  assert.match(rehearsal, /workflow_dispatch:/);
  const native = job(rehearsal, 'native');
  for (const os of ['linux_amd64', 'linux_arm64', 'darwin_amd64', 'darwin_arm64', 'windows_amd64']) {
    assert.ok(native.includes('pg_sage_' + os + '.'), os);
  }
});

test('rehearsals retain the full untagged run and uninterrupted race suites', () => {
  const plain = job(live, 'standard');
  assert.match(plain, /github\.event_name == 'workflow_dispatch' && inputs\.release_rehearsal/);
  assert.match(plain, /go test -cover -count=1 -p 3 -json -timeout 5400s \.\/\.\.\./);
  assert.doesNotMatch(plain, /-tags=|-skip\b|continue-on-error: true/);
  assert.match(plain, /go run \.\/cmd\/covfloor < \.\.\/standard.json/);
  assert.match(plain, /go run \.\/cmd\/skipbudget -pg 17/);
  for (const name of ['test', 'integration-matrix']) {
    const run = job(live, name);
    assert.match(run, /go test \.\/\.\.\. -race -cover -tags=integration -count=1 -timeout 2400s/);
    assert.match(run, /go run \.\/cmd\/skipbudget -pg/);
    assert.doesNotMatch(run, /continue-on-error: true/);
  }
});

test('deploy the site only after publishing a stable release', () => {
  const publish = job(live, 'publish-docs');
  assert.match(publish, /needs: \[publish-release\]/);
  assert.match(publish, /github\.event_name == 'push' && startsWith\(github\.ref, 'refs\/tags\/v'\)/);
  assert.match(publish, /&&\s+!contains\(github\.ref_name, '-'\)/);
  assert.doesNotMatch(publish, /always\(\)|continue-on-error/);
  assert.match(publish, /uses: \.\/\.github\/workflows\/docs\.yml/);
  assert.ok(job(live, 'publish-release').includes('--draft=false'));
});

test('a performance-only run must execute both gates on an isolated server', () => {
  const body = job(read('.github/workflows/perfgate.yml'), 'perfgate');
  assert.match(body, /SAGE_TEST_DATABASE_URL: .*127\.0\.0\.1:5432\//);
  assert.match(body, /SAGE_TEST_EXCLUSIVE_URL: .*127\.0\.0\.1:5433\//);
  for (const name of ['postgres', 'postgres-exclusive']) {
    assert.ok(body.includes('verify-test-postgres.sh ' + '$' + '{{ job.services.' + name + '.id }}'));
  }
  assert.match(body, /go test .* -tags=perfgate/);
  assert.match(body, /-count=1 .* -json/);
  assert.match(body, /go run \.\/cmd\/skipbudget -pg 17/);
  for (const required of ['TestPerfGate', 'TestPerfGateFirstLook']) {
    assert.ok(body.includes("-require 'cmd/pg_sage_sidecar " + required + "'"));
  }
  assert.match(body, /if-no-files-found: error/);
});

test('the runner verifies a read-only container build using its own signing directory', () => {
  const build = job(rehearsal, 'build');
  assert.match(build, /work="\$\(mktemp -d "\$RUNNER_TEMP\/rehearsal\.XXXXXX"\)"/);
  assert.match(build, /-pubout -out "\$work\/rehearsal\.pub"/);
  assert.match(build, /-in checksums\.txt -out "\$work\/rehearsal\.sig"/);
  assert.match(build, /-sigfile "\$work\/rehearsal\.sig"/);
  assert.match(build, /-verify -pubin -inkey "\$work\/rehearsal\.pub"/);
  assert.doesNotMatch(build, /-out rehearsal\.|chmod 777|sudo chown/);
});

test('tag publication waits for Windows key persistence and alert rule checks', () => {
  const needs = job(live, 'release').match(/needs: \[([^\]]+)\]/);
  assert.ok(needs);
  const jobs = needs[1].split(',').map(s => s.trim());
  for (const name of ['windows-key-files', 'alert-rules']) {
    assert.ok(jobs.includes(name), 'missing required release check ' + name);
    assert.match(job(live, name), /needs: \[proof\]/);
  }
  assert.match(job(live, 'archive-smoke'), /needs: \[release\]/);
  assert.match(job(live, 'docker-manifest'), /needs\.archive-smoke\.result == 'success'/);
  assert.match(job(live, 'publish-release'), /needs: \[release, archive-smoke, docker-manifest\]/);
});

test('both dry runs use the schema version in this tree and the exact commit', () => {
  const config = read('.goreleaser.yml');
  const template = '{{ mustReadFile "VERSION" }}-SNAPSHOT-{{ .Commit }}';
  assert.ok(config.includes("snapshot:\n  version_template: '" + template + "'"));
  const build = job(rehearsal, 'build');
  const dry = job(live, 'release-dry-run');
  for (const [owner, prefix] of [[build, '../'], [dry, '']]) {
    const expected = 'test "$version" = "$(cat ' + prefix + 'VERSION)-SNAPSHOT-$GITHUB_SHA"';
    const at = owner.indexOf(expected);
    assert.ok(at > 0 && owner.slice(0, at).includes('version=$(jq -er .version'));
    assert.match(owner.slice(at), /version=\$version|smoke-version\.sh "\$version"/);
  }
  assert.doesNotMatch(job(live, 'release'), /--snapshot/);
});
