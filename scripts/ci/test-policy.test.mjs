import assert from 'node:assert/strict'
import { test } from 'node:test'
import { changes } from './test-policy.mjs'

test('exceptions shrink by file and target, without transferring places', () => {
  const from = 'path\tu.md\t2\twhy\n# note\npath\two.go\t1\twhy'
  const check = to => changes('sidecar/.source-tests', from, to)
  assert.deepEqual(check('path\tu.md\t1\tcontract'), [])
  assert.deepEqual(check(''), [])
  assert.deepEqual(check('new\tu.md\t1\twhy'), ['new: u.md'])
  assert.deepEqual(check('path\tu.md\t3\twhy'), ['path: u.md'])
  assert.throws(() => check('path\tu.md\tno\twhy'), /invalid/)
})

test('a sentence exemption cannot move or duplicate', () => {
  const row = ['src/Page.test.jsx', 'getByText', 'one two three four five']
  const check = rows => changes('sidecar/web/.wording-tests.json',
    JSON.stringify([row]), JSON.stringify(rows))
  assert.deepEqual(check([]), [])
  assert.deepEqual(check([row]), [])
  assert.deepEqual(check([row, row]), ['src/Page.test.jsx: getByText'])
  assert.deepEqual(check([[row[0], 'findByText', row[2]]]), ['src/Page.test.jsx: findByText'])
  assert.deepEqual(check([[row[0], row[1], row[2] + '!']]), ['src/Page.test.jsx: getByText'])
})
