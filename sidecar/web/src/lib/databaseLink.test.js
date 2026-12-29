import { expect, it } from 'vitest'
import { databaseLinkIssue } from './databaseLink'
import { resolveSelectedDB } from './selectedDatabase'

const upgrade = '/advanced/upgrade'
const shop = upgrade + '?database=shop'
const one = { data: { databases: [{ name: 'warehouse' }] } }
const pair = { data: { databases: [{ name: 'shop' }, { name: 'warehouse' }] } }
const duplicate = { data: { databases: [{ name: 'shop' }, { name: 'shop' }] } }
const none = { data: { databases: [] } }
const offline = { ...pair, error: 'inventory unavailable' }
const issueCases = [
  ['retired member', shop, one, 'all', 'missing'],
  ['unrelated picker', shop, one, 'warehouse', 'missing'],
  ['retired picker choice', upgrade, one, 'shop', 'missing'],
  ['stale list', shop, { ...pair, stale: true }, 'shop', 'offline'],
  ['failed list', shop, offline, 'all', 'offline'],
  ['failed picker list', upgrade, offline, 'shop', 'offline'],
  ['first load', shop, { loading: true }, 'all', 'loading'],
  ['refreshing', shop, { ...pair, loading: true }, 'shop', 'loading'],
  ['no inventory', shop, {}, 'all', 'loading'],
  ['empty list', shop, none, 'shop', 'missing'],
  ['null list', shop, { data: { databases: null } }, 'all', 'missing'],
  ['missing list', shop, { data: {} }, 'all', 'offline'],
  ['broken list', shop, { data: { databases: [null] } }, 'shop', 'offline'],
  ['ambiguous inventory', shop, duplicate, 'all', 'missing'],
  ['ambiguous picker', upgrade, duplicate, 'shop', 'missing'],
  ['repeated link', shop + '&database=shop', pair, 'all', 'invalid'],
  ['two choices', shop + '&database=warehouse', pair, 'shop', 'invalid'],
  ['empty choice', upgrade + '?database=', one, 'warehouse', 'invalid'],
  ['blank name', upgrade + '?database=%20', one, 'warehouse', 'invalid'],
  ['reserved alias', upgrade + '?database=all', one, 'all', 'invalid'],
  ['shorthand here', upgrade + '?db=shop', one, 'all', 'invalid'],
  ['unexpected shorthand', shop + '&db=shop', pair, 'all', 'invalid'],
  ['exact destination', shop, pair, 'all', null],
  ['link overrides picker', shop, pair, 'warehouse', null],
  ['link overrides old choice', shop, pair, 'gone', null],
  ['stored single', upgrade, one, 'warehouse', null],
  ['unlinked first visit', upgrade, one, 'all', null],
  ['unlinked all databases', upgrade, pair, 'all', null],
  ['unlinked no choice', upgrade, none, '', null],
  ['standalone page', '/cases?database=shop', one, 'all', null],
  ['ordinary fleet', '/database?database=shop', one, 'all', 'missing'],
  ['existing selection', '/ledger', one, 'shop', null],
  ['review pin', '/advanced/checkup?run=5&database=shop', one, 'all', 'pin'],
  ['normal review', '/advanced/checkup?database=shop', pair, 'all', null],
  ['change link', '/changes?database=shop', one, 'all', 'missing'],
  ['plain inbox', '/', offline, 'shop', null],
]

function destination(route, fleet, selected) {
  if (databaseLinkIssue(route, fleet, selected)) return null
  const requested = new URLSearchParams(route.split('?')[1]).get('database')
  return resolveSelectedDB(requested || selected, fleet.data.databases)
}

const transitions = [
  ['named', shop, 'warehouse', ['shop', null, null, null, 'shop']],
  ['remembered', upgrade, 'shop', ['shop', null, null, null, 'shop']],
]

it.each(issueCases)('resolves the upgrade destination for %s', (_, route, fleet, prior, want) => {
  expect(databaseLinkIssue(route, fleet, prior)).toBe(want)
})

// Pure selection receives immutable inventory snapshots. Interleave a late stale
// snapshot with a disappearance and a return. Transport cancellation is separate.
it.each(transitions)('keeps a %s choice through inventory changes', (_, route, prior, wanted) => {
  const snapshots = [pair, one, offline, none, pair]
  expect(snapshots.map(fleet => destination(route, fleet, prior))).toEqual(wanted)
})

it('keeps the default picker and a deliberate alternative available', () => {
  expect(destination(upgrade, one, 'all')).toBe('warehouse')
  expect(destination(upgrade + '?database=warehouse', one, 'shop')).toBe('warehouse')
  expect(destination(upgrade, pair, 'all')).toBe('all')
})
