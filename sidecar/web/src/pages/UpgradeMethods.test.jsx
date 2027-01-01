import { afterEach, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, screen, within } from '@testing-library/react'
import { UpgradePage } from './UpgradePage'
import { verified19 } from './upgradeEvidence.fixture'

const inPlace = 'pg_upgrade'
const logical = 'logical'
const blue = 'blue_green'
const fleet = ['shop', 'orders', 'peer18', 'peer19']
const method = 'Upgrade method'
const version = 'Target version'
const peer = 'Compare extensions with a database at that version'
const labels = ['In place (pg_upgrade)', 'Logical replication', 'Blue/green']
const title = 'Extensions available on the target'
const reason = 'The receiver needs a package it can install before copying.'
const split = '1 blocked, 1 more to review'
const refusal = 'no fresh installation available. Obtain a compatible package before copying'
const warning = 'prepare a compatible installation before copying. ' +
  "The target offers 1.8 and defaults to 1.8. A source column needs this extension's type"
const clear = /nothing found that blocks it|no blockers found|found no blockers/i
const known = { state: 'known', items: [] }
const first = {
  order: 1, step: 'resolve_blockers', title: 'Resolve the blockers', owner: 'operator',
}

// Synthetic HTTP projection. The requested alias need not equal current_database().
function brief(mode = inPlace, major = 19, member = '', source = 'shop') {
  return {
    requested_database: source, database: 'app', source: { major: 17, version_num: 170004 },
    newest_major: 19, target: { major }, method: mode,
    ...(member ? { target_database: member } : {}),
    blockers: { ...known, summary: 'no blockers found' },
    extension_path: known, slot_plan: known, collation_reindex: known,
    checklist: [{ ...first, detail: 'no blockers found' }],
  }
}

function checked(major = 19, member = '', source = 'shop') {
  const evidence = major === 19 ? verified19 : { settings: verified19.settings }
  return { ...evidence, ...brief(inPlace, major, member, source) }
}

function mixed(mode, major = 19, member = 'peer19') {
  return {
    ...brief(mode, major, member),
    blockers: {
      state: 'known', summary: '1 blocker', items: [{ check: 'U2', title, reason, total: 2 }],
    },
    extension_path: { state: 'known', items: [
      { extension: 'astra_patch', installed_version: '1.0', target_versions: [],
        path: refusal, blocker: true },
      { extension: 'hstore', installed_version: '1.8', target_versions: ['1.8'],
        path: warning, blocker: false },
    ] },
    checklist: [
      { ...first, detail: 'U2 ' + title + ' (' + split + ')' },
      { order: 2, step: 'extension_path', title: "Prepare each extension's path", owner: 'operator',
        detail: 'astra_patch 1.0: ' + refusal + '; hstore 1.8: ' + warning },
    ],
  }
}

function unverified() {
  const detail = 'Verify U2 ' + title + ' before upgrading.'
  return {
    ...brief(logical),
    blockers: { state: 'unknown', reason: detail, items: [], unknown_checks: ['U2'] },
    extension_path: { state: 'unknown', reason: 'no target_database was named', items: [] },
    checklist: [{ ...first, detail }],
  }
}

function view(source = 'shop', names = fleet) {
  return <UpgradePage database={source} databases={names.map(name => ({ name }))} />
}

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

// Ignore abort in the transport so an obsolete response really reaches the client.
function openPage() {
  const requests = []
  vi.stubGlobal('fetch', vi.fn((url, init) => new Promise(resolve => {
    requests.push({
      url, init,
      async reply(body, status = 200) {
        await act(async () => { resolve(Response.json(body, { status })) })
      },
    })
  })))
  const { rerender } = render(view())
  function take() {
    expect(requests).toHaveLength(1)
    return requests.shift()
  }
  return { take, rerender, requests }
}

// Compare every pair, retaining repeated parameters. Query order is immaterial.
function request(page, mode, major = '', member = '', source = 'shop') {
  const call = page.take()
  const expected = [['method', mode]]
  if (major) expected.push(['target_major', String(major)])
  if (member) expected.push(['target_database', member])
  expect(call.init.method ?? 'GET').toBe('GET')
  const [path, query, ...extra] = call.url.split('?')
  expect(extra).toHaveLength(0)
  expect(path).toBe('/api/v1/databases/' + source + '/upgrade-brief')
  expect([...new URLSearchParams(query)].sort()).toEqual(expected.sort())
  expect(call.init.signal.aborted).toBe(false)
  return call
}

const choice = name => screen.getByRole('combobox', { name })
const pick = (name, value) => fireEvent.change(choice(name), { target: { value } })
const click = name => fireEvent.click(screen.getByRole('button', { name }))
const section = name => screen.getByRole('heading', { name }).parentElement

function controls(mode, major, member) {
  expect(choice(method)).toHaveValue(mode)
  expect(choice(version)).toHaveValue(String(major))
  expect(choice(peer)).toHaveValue(member)
}

function expectClear(major = 19, source = 'shop') {
  const verdict = major === 19
    ? `The checks for ${source} found no blockers.` : 'Nothing found that blocks it.'
  const step = major === 19 ? 'Rehearse the upgrade on a full copy.' : 'no blockers found'
  expect(section('What blocks it')).toHaveTextContent(verdict)
  expect(section('Steps')).toHaveTextContent(step)
}

function hiddenReport() {
  for (const name of ['What blocks it', 'What needs care', 'Steps']) {
    expect(screen.queryByRole('heading', { name })).toBeNull()
  }
  expect(document.body).not.toHaveTextContent(clear)
  expect(document.body).not.toHaveTextContent(/astra_patch|hstore|1 blocked/)
}

function rejected() {
  expect(screen.getByRole('alert')).toHaveTextContent(/did not match/i)
  hiddenReport()
  for (const name of ['Retry', 'Reset choices']) {
    expect(screen.getByRole('button', { name })).toBeEnabled()
  }
}

function checkMixed() {
  const blockers = section('What blocks it')
  expect(blockers).toHaveTextContent(title)
  expect(blockers).toHaveTextContent(reason)
  const care = within(section('What needs care'))
  const blocked = care.getByText('astra_patch').closest('p')
  const review = care.getByText('hstore').closest('p')
  expect(blocked).toHaveTextContent(refusal)
  expect(blocked).toHaveTextContent('Blocks this upgrade')
  expect(blocked).not.toHaveTextContent(/source column/)
  expect(review).toHaveTextContent(warning)
  expect(review).not.toHaveTextContent(/Blocks this upgrade|no fresh installation/)
  expect(care.getAllByText(/Blocks this upgrade/)).toHaveLength(1)
  const steps = section('Steps')
  expect(steps).toHaveTextContent(/pg_sage will not perform the upgrade/)
  const items = within(steps).getAllByRole('listitem')
  expect(items).toHaveLength(2)
  expect(items[0]).toHaveTextContent('Resolve the blockers')
  expect(items[0]).toHaveTextContent('U2 ' + title + ' (' + split + ')')
  expect(steps.textContent.split(split)).toHaveLength(2)
  expect(items[1]).toHaveTextContent(warning)
  expect(document.body).not.toHaveTextContent(clear)
}

// Let each negative case reach its own bad response, independent of the URL contract test.
async function start() {
  const page = openPage()
  await page.take().reply(brief())
  expect(screen.getByRole('heading', { name: 'Steps' })).toBeVisible()
  return page
}

async function paired(major = 19) {
  const page = await start()
  if (major === 18) {
    pick(version, '18')
    await request(page, inPlace, 18).reply(brief(inPlace, 18))
  }
  const member = 'peer' + major
  pick(peer, member)
  await request(page, inPlace, major === 18 ? 18 : '', member)
    .reply(checked(major, member))
  expectClear(major)
  return page
}

it('U01 offers three methods and starts in place without a peer', async () => {
  const page = openPage()
  await request(page, inPlace).reply(brief())
  controls(inPlace, 19, '')
  const options = within(choice(method)).getAllByRole('option')
  expect(options.map(o => o.value)).toEqual([inPlace, logical, blue])
  expect(options.map(o => o.textContent)).toEqual(labels)
  expect(choice(peer)).toHaveDisplayValue('No comparison')
  expect(within(choice(peer)).queryByRole('option', { name: 'shop' })).toBeNull()
  expect(page.requests).toHaveLength(0)
})

it('U02 accepts an omitted method on the legacy default only', async () => {
  const page = openPage()
  await page.take().reply({ ...checked(), method: undefined })
  controls(inPlace, 19, '')
  expectClear()
})

it.each([
  ['U03', 'wrong default method', { method: blue }],
  ['U04', 'null method', { method: null }],
  ['U05', 'empty method', { method: '' }],
  ['U06', 'wrong source alias', { requested_database: 'orders' }],
  ['U07', 'older implicit target', { target: { major: 18 } }],
  ['U08', 'unsolicited peer', { target_database: 'peer19' }],
  ['U09', 'non-numeric source major', { source: { major: '17' } }],
  ['U10', 'zero source major', { source: { major: 0 } }],
  ['U11', 'non-numeric newest major', { newest_major: '19' }],
  ['U12', 'missing target', { target: null }],
])('%s rejects %s', async (_id, _case, patch) => {
  const page = openPage()
  await page.take().reply({ ...brief(), ...patch })
  rejected()
})

it.each([
  ['U13', logical], ['U14', blue],
])('%s separates the blocked package and column warning for %s', async (_id, mode) => {
  const page = await paired()
  pick(method, mode)
  hiddenReport()
  await request(page, mode, '', 'peer19').reply(mixed(mode))
  controls(mode, 19, 'peer19')
  checkMixed()
})

it('U15 keeps an explicit major and peer on method change, clears peer on version change',
  async () => {
    const page = await paired(18)
    pick(method, logical)
    await request(page, logical, 18, 'peer18').reply(mixed(logical, 18, 'peer18'))
    controls(logical, 18, 'peer18')
    checkMixed()
    pick(version, '19')
    hiddenReport()
    await request(page, logical, 19).reply(unverified())
    controls(logical, 19, '')
    expect(section('What blocks it')).toHaveTextContent('Not checked: U2')
    expect(document.body).not.toHaveTextContent(clear)
  })

it.each([
  ['U16', 'wrong method', { method: inPlace }],
  ['U17', 'missing method', { method: undefined }],
  ['U18', 'wrong explicit major', { target: { major: 19 } }],
  ['U19', 'wrong source alias', { requested_database: 'orders' }],
  ['U20', 'wrong peer', { target_database: 'peer19' }],
  ['U21', 'missing peer', { target_database: undefined }],
])('%s rejects %s on a logical comparison', async (_id, _case, patch) => {
  const page = await paired(18)
  pick(method, logical)
  await request(page, logical, 18, 'peer18').reply({ ...mixed(logical, 18, 'peer18'), ...patch })
  rejected()
})

it('U22 retries the same request after a failed comparison', async () => {
  const page = await paired(18)
  pick(method, blue)
  await request(page, blue, 18, 'peer18').reply({ error: 'Comparison failed' }, 503)
  expect(screen.getByRole('alert')).toHaveTextContent('Comparison failed')
  hiddenReport()
  click('Retry')
  await request(page, blue, 18, 'peer18').reply(mixed(blue, 18, 'peer18'))
  controls(blue, 18, 'peer18')
  checkMixed()
})

it('U23 resets every choice after a mismatched reply', async () => {
  const page = await paired(18)
  pick(method, blue)
  await request(page, blue, 18, 'peer18').reply(mixed(logical, 18, 'peer18'))
  rejected()
  click('Reset choices')
  await request(page, inPlace).reply(checked())
  controls(inPlace, 19, '')
  expectClear()
  expect(page.requests).toHaveLength(0)
})

it('U24 keeps the newer comparison when method replies arrive backwards', async () => {
  const page = await paired()
  pick(method, logical)
  const late = request(page, logical, '', 'peer19')
  hiddenReport()
  expect(choice(method)).toBeEnabled()
  pick(method, blue)
  const latest = request(page, blue, '', 'peer19')
  expect(late.init.signal.aborted).toBe(true)
  await latest.reply(mixed(blue))
  checkMixed()
  await late.reply(brief(logical, 19, 'peer19'))
  controls(blue, 19, 'peer19')
  checkMixed()
  expect(screen.queryByRole('alert')).toBeNull()
})

it('U25 starts fresh on a new source while an old comparison is pending', async () => {
  const page = await paired(18)
  pick(method, logical)
  const late = request(page, logical, 18, 'peer18')
  page.rerender(view('orders'))
  hiddenReport()
  expect(late.init.signal.aborted).toBe(true)
  await request(page, inPlace, '', '', 'orders').reply(checked(19, '', 'orders'))
  await late.reply(mixed(logical, 18, 'peer18'))
  controls(inPlace, 19, '')
  expect(screen.getByRole('heading', { name: 'Plan an upgrade of orders' })).toBeVisible()
  expectClear(19, 'orders')
  expect(document.body).not.toHaveTextContent(/astra_patch|hstore/)
  expect(screen.queryByRole('alert')).toBeNull()
})

it('U26 replaces a removed peer with a fresh unverified report', async () => {
  const page = await paired()
  pick(method, logical)
  await request(page, logical, '', 'peer19').reply(mixed(logical))
  checkMixed()
  page.rerender(view('shop', ['shop', 'orders']))
  hiddenReport()
  await request(page, logical).reply(unverified())
  controls(logical, 19, '')
  expect(section('What blocks it')).toHaveTextContent('Not checked: U2')
  expect(section('What needs care')).toHaveTextContent('no target_database was named')
  expect(document.body).not.toHaveTextContent(clear)
  page.rerender(view())
  controls(logical, 19, '')
  expect(page.requests).toHaveLength(0)
  expect(document.body).not.toHaveTextContent(/astra_patch|hstore/)
})

it('U27 discards a late reply when the last peer disappears', async () => {
  const page = await paired()
  pick(method, logical)
  const late = request(page, logical, '', 'peer19')
  page.rerender(view('shop', ['shop']))
  hiddenReport()
  expect(late.init.signal.aborted).toBe(true)
  await request(page, logical).reply(unverified())
  await late.reply(mixed(logical))
  expect(choice(method)).toHaveValue(logical)
  expect(screen.queryByRole('combobox', { name: peer })).toBeNull()
  expect(section('What blocks it')).toHaveTextContent('Not checked: U2')
  expect(document.body).not.toHaveTextContent(/astra_patch|hstore/)
  expect(document.body).not.toHaveTextContent(clear)
  expect(screen.queryByRole('alert')).toBeNull()
})

it('U28 clears receiver advice on return to an in-place comparison', async () => {
  const page = await paired(18)
  pick(method, logical)
  await request(page, logical, 18, 'peer18').reply(mixed(logical, 18, 'peer18'))
  checkMixed()
  pick(method, inPlace)
  hiddenReport()
  await request(page, inPlace, 18, 'peer18').reply(checked(18, 'peer18'))
  controls(inPlace, 18, 'peer18')
  expectClear(18)
  expect(document.body).not.toHaveTextContent(/source column|Blocks this upgrade|1 blocked/)
})

it('U29 rejects a numeric peer even with no comparison selected', async () => {
  const page = openPage()
  await page.take().reply({ ...brief(), target_database: 0 })
  rejected()
})

it('U30 resets a method-only error with a single default read', async () => {
  const page = await start()
  pick(method, logical)
  await request(page, logical).reply(brief(blue))
  rejected()
  click('Reset choices')
  await request(page, inPlace).reply(brief())
  controls(inPlace, 19, '')
  expect(page.requests).toHaveLength(0)
})

it('U31 rejects a missing method on a named in-place comparison', async () => {
  const page = await start()
  pick(peer, 'peer19')
  await request(page, inPlace, '', 'peer19').reply({
    ...brief(inPlace, 19, 'peer19'), method: undefined,
  })
  rejected()
})
