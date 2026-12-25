import { expect, it } from 'vitest'
import { aliasProblem } from './databaseAlias'

// Stateless shared boundary. The UI tests exercise database switches and concurrent requests.
it.each(['A', 'ALL', 'all.prod', '...', 'app_1-A', 'a'.repeat(63)])(
  'recognizes the exact concrete alias %s', name => expect(aliasProblem(name)).toBe(''))

it.each([null, undefined, true, 0, { name: 'orders' }, ['orders'], '', 'a'.repeat(64),
  'orders?view=admin', 'a/b', 'orders ', ' x', 'ç'])(
  'rejects invalid or implicitly stringified database names %#', name =>
    expect(aliasProblem(name)).toMatch(/1 to 63/))

it.each(['all', '.', '..'])('refuses a reserved route token %s', name =>
  expect(aliasProblem(name)).toMatch(/reserved/))
