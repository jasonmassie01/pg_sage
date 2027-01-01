import { expect, it } from 'vitest'
import { findRoute } from '../routes'
import { databaseLinkIssue } from './databaseLink'

const sole = { data: { databases: [{ name: 'east' }] } }
const links = [
  ['named', '#/advanced/upgrade?database=west', 'all', 'missing'],
  ['remembered', '#/advanced/upgrade', 'west', 'missing'],
  ['visible', '#/advanced/upgrade?database=east', 'west', null],
  ['ambiguous', '#/advanced/upgrade?database=east&database=west', 'all', 'invalid'],
  ['blank name', '#/advanced/upgrade?database=', 'east', 'invalid'],
  ['default', '#/advanced/upgrade', 'all', null],
]

// The guard must recognize the same path that the renderer matches.
// No asynchronous work or mutable state participates in matching.
it.each(links)('guards a %s destination on the matched upgrade route', (_, route, prior, want) => {
  expect(findRoute(route).id).toBe('upgrade')
  expect(databaseLinkIssue(route, sole, prior)).toBe(want)
})
