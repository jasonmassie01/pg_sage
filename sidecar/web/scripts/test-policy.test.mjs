import assert from 'node:assert/strict'
import { test } from 'vitest'
import { Linter } from 'eslint'
import { rule } from './test-policy.mjs'

function violations(source, legacy = []) {
  return new Linter().verify(source, {
    plugins: { behavior: { rules: { lookup: rule(legacy) } } },
    rules: { 'behavior/lookup': 'error' },
  }, { filename: 'example.test.js' })
}

test('prefers controls over paragraph lookups', () => {
  assert.equal(violations("screen.getByText('one two three four')").length, 0)
  assert.equal(violations("screen.queryByText('one two three four five')").length, 1)
  assert.equal(violations("findByText('one  two three four five')").length, 1)
  assert.equal(violations("screen.getByRole('button', {name:'one two three four five'})").length, 0)
  assert.equal(violations('screen.getByText(/a deliberately partial sentence match/)').length, 0)
})

test('historical exceptions never allow a second copy or a different sentence', () => {
  const old = 'one two three four five'
  const row = [['example.test.js', 'getByText', old]]
  const source = "screen.getByText('" + old + "');"
  assert.equal(violations(source, row).length, 0)
  assert.equal(violations(source + source, row).length, 1)
  assert.equal(violations(source.replace('five', 'six'), row).length, 1)
})
