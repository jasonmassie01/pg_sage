import assert from 'node:assert/strict';
import { test } from 'node:test';
import { plan, commands, summarize } from './go-shards.mjs';

test('shards cover each package and every split test once, including new tests', () => {
  const packages = ['pkg/a', 'pkg/b', 'pkg/c', 'pkg/d'];
  const tests = ['TestSlow', 'TestNew', 'TestOther'];
  const weights = { 'pkg/a': { seconds: 300, tests: { TestSlow: 220 } }, 'pkg/c': 55 };
  const shards = plan(packages, { 'pkg/a': tests }, weights, 3);
  assert.equal(shards.length, 3);
  const all = shards.flatMap(commands);
  const plain = all.flat().filter(a => /^pkg\/[bcd]$/.test(a)).sort();
  assert.deepEqual(plain, packages.slice(1));
  const split = all.filter(args => args.includes('pkg/a'));
  assert.equal(split.filter(args => args.includes('-skip')).length, 1);
  for (const name of [...tests, 'TestNewer', 'ExampleFoo', 'TestSlowAgain']) {
    const matches = split.filter(args => {
      const yes = args.includes('-run');
      const input = args[args.indexOf(yes ? '-run' : '-skip') + 1];
      return new RegExp(input).test(name) === yes;
    });
    assert.equal(matches.length, 1, name);
  }
  for (const args of all) {
    assert.equal(args.includes('-count=1') && args.includes('-cover'), true);
  }
  assert.deepEqual(plan(packages.slice().reverse(), { 'pkg/a': tests }, weights, 3), shards);
});

test('invalid shard plans fail closed and unknown packages still run', () => {
  for (const n of [0, -1, NaN]) assert.throws(() => plan(['a'], {}, {}, n));
  assert.throws(() => plan([], {}, {}, 6));
  assert.throws(() => plan(['a'], { a: [] }, {}, 6));
  const cmd = commands(plan(['new'], {}, {}, 1)[0]);
  assert.equal(cmd.length, 1);
  assert.equal(cmd[0].at(-1), 'new');
});

test('summary excludes subtests and records top-level timing evidence', () => {
  const rows = [
    { Package: 'p', Test: 'TestA/sub', Action: 'pass', Elapsed: 8 },
    { Package: 'p', Test: 'TestA', Action: 'pass', Elapsed: 10 },
    { Package: 'p', Test: 'TestB', Action: 'fail', Elapsed: 2 },
    { Package: 'p', Action: 'fail', Elapsed: 12 },
  ];
  assert.deepEqual(summarize(rows), { p: { seconds: 12, tests: { TestA: 10, TestB: 2 } } });
});

test('run the full auth timing package alone on its assigned shard', () => {
  const auth = 'github.com/pg-sage/sidecar/internal/auth';
  const packages = [auth, auth + '/oidc', 'pkg/b', 'pkg/c', 'pkg/d', 'pkg/e', 'pkg/f'];
  const flags = ['test', '-count=1', '-cover', '-json', '-tags=integration', '-timeout=2400s'];
  for (const count of [1, 6]) {
    const shards = plan([...packages, auth], {}, {}, count);
    const owner = shards.find(s => s.tasks.some(t => t.pkg === auth));
    const own = commands(owner).filter(args => args.includes(auth));
    assert.deepEqual(own, [[...flags, auth]]);
    const all = shards.flatMap(commands);
    const tested = all.flatMap(args => args.slice(flags.length));
    assert.deepEqual(tested.sort(), [...packages].sort());
    assert.ok(all.every(args => args.length > flags.length));
    if (count === 1) assert.equal(all.length, 2);
  }
});

test('keep auth separate without changing split invocations on the same shard', () => {
  const auth = 'github.com/pg-sage/sidecar/internal/auth';
  const packages = ['pkg/x', 'pkg/y', 'pkg/z'];
  const split = { 'pkg/x': ['TestOne', 'TestTwo'] };
  const planned = list => plan(list, split, {}, 1).flatMap(commands);
  const mixed = planned([...packages, auth]);
  assert.deepEqual(mixed.filter(args => !args.includes(auth)), planned(packages));
  assert.deepEqual(commands(plan([auth], {}, {}, 1)[0]), mixed.filter(args => args.includes(auth)));
});

test('a longer auth runtime cannot divide its tests across shards', () => {
  const auth = 'github.com/pg-sage/sidecar/internal/auth';
  const split = { [auth]: ['TestOne', 'TestTwo'] };
  const shards = plan([auth], split, { [auth]: { seconds: 140 } }, 6);
  const all = shards.flatMap(commands);
  assert.equal(all.length, 1);
  assert.deepEqual(all, plan([auth], {}, {}, 1).flatMap(commands));
});
