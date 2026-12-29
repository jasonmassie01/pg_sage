import { expect, it } from 'vitest'
import { routeParameters } from '../routes'
import { databaseLinkIssue } from './databaseLink'
import { resolveSelectedDB } from './selectedDatabase'

const fleet = { data: { databases: [{ name: 'east' }, { name: 'west' }] } }
const cases = [
  ['note', 'note=which?now&database=west', 'east', 'west'],
  ['note with all', 'note=which?now&database=east', 'all', 'east'],
  ['tag', 'tag=October?&database=west', 'east', 'west'],
  ['space and note', 'note=this+one?&database=west', 'east', 'west'],
  ['encoded', 'note=which%3Fnow&database=west', 'east', 'west'],
  ['encoded key', 'note=x?&data%62ase=west', 'east', 'west'],
  ['multiple marks', 'q=one?two?three?&database=west', 'east', 'west'],
  ['empty value', 'note=?&database=west', 'east', 'west'],
  ['choice first', 'database=east&note=which?now', 'west', 'east'],
  ['remembered', 'note=which?now', 'west', 'west'],
  ['ordinary default', '', 'all', 'all'],
  ['two destinations', 'database=east&note=x?&database=west', 'west', null],
  ['bad name', 'note=x?&database=west?', 'east', null],
  ['retired', 'note=x?&database=gone', 'east', null],
  ['empty name', 'note=x?&database=', 'east', null],
]

function chosen(query, prior) {
  const route = '/advanced/upgrade?' + query
  if (databaseLinkIssue(route, fleet, prior)) return null
  const params = routeParameters(route)
  const db = params.get('database')
  if (!db && params.get('tag')) return 'all'
  return resolveSelectedDB(db || prior, fleet.data.databases)
}

// Stateless parsing has no mutable request. Check each route in both navigation orders.
it.each(cases)('uses the same complete query for %s', (_, query, prior, want) => {
  expect(chosen(query, prior)).toBe(want)
  expect(chosen('database=east', 'west')).toBe('east')
  expect(chosen(query, prior)).toBe(want)
})

it('preserves note and repeated tag fields on a deliberate change', () => {
  const before = routeParameters('/advanced/upgrade?note=which?now&database=west&tag=x&tag=y')
  const next = new URLSearchParams(before)
  next.delete('database')
  expect(next.get('note')).toBe('which?now')
  expect(next.getAll('tag')).toEqual(['x', 'y'])
  expect(before.get('database')).toBe('west')
})
