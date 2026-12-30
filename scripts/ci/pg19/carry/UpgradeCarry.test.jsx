import { afterEach, expect, it, vi } from 'vitest'
import { act, cleanup, render, screen, within } from '@testing-library/react'
import { UpgradePage } from './UpgradePage'
import briefs from './UpgradeCarry.sample.json'

const alias = 'carry-source'
const compare = 'Cluster-wide defaults can disappear during pg_upgrade. ' +
  'Compare them on the copy before cutover.'
const keep = 'Compare this default on the copy. Reapply it only if needed and supported.'
const removed = 'PostgreSQL 19 removed this setting. Do not reapply it on the copy.'
const routine = 'PostgreSQL 19 requires this setting to be on. Test string literals with it ' +
  'enabled, then reset the override.'
const globals = ['work_mem', 'escape_string_warning', 'other cluster defaults']

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

function checkSample(brief, groups, routines) {
  expect(Object.keys(briefs).sort()).toEqual(['bounded', 'fresh', 'mixed', 'routines', 'writer'])
  expect(brief).not.toHaveProperty('requested_database')
  expect(brief).not.toHaveProperty('newest_major')
  expect(brief.database).toMatch(/\S/)
  expect(brief.database).not.toBe(alias)
  expect(brief).toMatchObject({
    method: 'pg_upgrade', source: { major: 18 }, target: { major: 19 },
    settings: { id: 'U6', status: routines ? 'block' : 'warn', total: groups + routines },
  })
  expect(brief.settings.incomplete).toBeFalsy()
  expect(brief.settings.rows).toHaveLength(Math.min(50, groups + routines))
}

async function show(brief) {
  // The live handler supplies these two fields outside upgradecheck.Brief.
  const view = { ...brief, requested_database: alias, newest_major: 19 }
  const fetchBrief = vi.fn().mockResolvedValue(Response.json(view))
  vi.stubGlobal('fetch', fetchBrief)
  const members = [{ name: 'another-source' }, { name: alias }]
  await act(async () => {
    render(<UpgradePage database={alias} databases={members} />)
  })
  expect(fetchBrief).toHaveBeenCalledTimes(1)
  const [url, options] = fetchBrief.mock.calls[0]
  expect(url).toBe('/api/v1/databases/carry-source/upgrade-brief?method=pg_upgrade')
  expect(options.method ?? 'GET').toBe('GET')
  expect(options.cache).toBe('no-store')
  expect(options.body).toBeUndefined()
  expect(screen.queryByRole('alert')).toBeNull()
  expect(screen.getByRole('heading', { name: 'Plan an upgrade of ' + alias })).toBeVisible()
  expect(screen.getByRole('combobox', { name: 'Target version' })).toHaveValue('19')
}

function panel(name) {
  const heading = screen.getByRole('heading', { name })
  expect(heading).toBeVisible()
  return heading.parentElement
}

function checkRows(settings, groups, routines) {
  const box = panel('Settings to review')
  const shown = within(box).getAllByRole('listitem')
  expect(shown).toHaveLength(settings.rows.length)
  expect(box).not.toHaveTextContent(/incomplete|no incompatible settings/i)
  const seen = []
  const functions = new Set()
  settings.rows.forEach((row, i) => {
    const { source, object, name, setting, change } = row
    if (source === 'global') {
      seen.push(name)
      expect(object).toBe('all roles and databases')
      const obsolete = name === 'escape_string_warning'
      expect(setting).toBe(obsolete ? 'on' : '')
      expect(change).toBe(obsolete ? removed : keep)
      expect(shown[i]).not.toHaveTextContent(/\breset\b/i)
    } else {
      expect(source).toBe('routine')
      expect(object).toMatch(/^public\.carry_(?:[0-9]|[1-5][0-9])\(\)$/)
      functions.add(object)
      expect([name, setting, change]).toEqual(['standard_conforming_strings', 'off', routine])
    }
    expect(shown[i]).toBeVisible()
    const lines = Array.from(shown[i].querySelectorAll('p'), p => p.textContent)
    const value = setting ? name + ' = ' + setting : name
    expect(lines).toEqual([source + ' · ' + object, value, change])
  })
  expect(seen.sort()).toEqual(globals.slice(0, groups).sort())
  expect(functions.size).toBe(Math.min(50 - groups, routines))
  const resets = document.body.textContent.match(/reset\b/gi) ?? []
  expect(resets).toHaveLength(functions.size)
  if (routines) {
    expect(box).toHaveTextContent('Showing 50 of ' + (groups + routines) + ' findings.')
  } else {
    expect(box).not.toHaveTextContent(/Showing \d+ of|reset/i)
    expect(settings.reason).toBe(compare)
    expect(box).toHaveTextContent(compare)
  }
}

function checkResolution(brief, first, groups, routines) {
  const box = panel('What blocks it')
  const actions = brief.blockers.items.filter(item => item.check === 'U6')
  const clear = /nothing found that blocks it|no blockers found/i
  expect(box).not.toHaveTextContent(/reset|(?:Incomplete|Not checked): U6/i)
  const detail = first.querySelector('p')
  expect(detail).toBeVisible()
  expect(detail.textContent).toBe(brief.checklist[0].detail)
  if (routines || brief.blockers.items.length || brief.blockers.state !== 'known') {
    expect(document.body).not.toHaveTextContent(clear)
  }
  if (!routines) {
    expect(actions).toEqual([])
    expect(detail).not.toHaveTextContent(/\bU6\b/)
    expect(box).not.toHaveTextContent(/stored settings|standard_conforming_strings/i)
    return
  }
  const title = groups ? 'Stored settings to fix before restore' :
    'Settings the target removed or renamed'
  const where = groups ? 'individual roles, databases or routines shown' : 'listed sources'
  const reason = 'Stored settings can stop pg_upgrade during restore even if its check succeeds. ' +
    'Remove or replace standard_conforming_strings at the ' + where + ', then rehearse on a copy.' +
    (groups ? ' ' + compare : '')
  expect(actions).toEqual([{ check: 'U6', title, total: 60, reason }])
  expect(box).toHaveTextContent(title)
  expect(box).toHaveTextContent(reason)
  expect(detail.textContent.match(/\bU6\b/g)).toHaveLength(1)
  expect(detail).toHaveTextContent('U6 ' + title + ' (60)')
}

function checkSteps(brief, groups, routines) {
  const box = panel('Steps')
  const list = within(box).getAllByRole('listitem')
  expect(list).toHaveLength(7)
  expect(box).not.toHaveTextContent(/\breset\b/i)
  checkResolution(brief, list[0], groups, routines)
  expect(list[4]).toHaveTextContent('Try the upgrade on a copy first · You')
  expect(list[4]).toHaveTextContent('Compare pg_column_compression on stored, non-NULL')
  expect(list[4]).toHaveTextContent(brief.checklist[4].detail)
  for (const [i, step] of list.entries()) {
    const expected = groups && i === 4 ? 1 : 0
    expect(step.textContent.split(compare).length - 1).toBe(expected)
    expect(step.textContent.match(/cluster-wide defaults/gi) ?? []).toHaveLength(expected)
    expect(step.textContent.match(/compare them on the copy/gi) ?? []).toHaveLength(expected)
  }
  if (groups) {
    expect(list[4].textContent.endsWith(compare)).toBe(true)
  } else {
    expect(document.body).not.toHaveTextContent(/cluster-wide defaults|compare them on the copy/i)
  }
}

async function verify(brief, groups, routines) {
  checkSample(brief, groups, routines)
  await show(brief)
  expect(document.body).not.toHaveTextContent(/maintenance_work_mem|idle_in_transaction_session/)
  expect(document.body).not.toHaveTextContent(/7777kB|67891kB|31001ms/)
  checkRows(brief.settings, groups, routines)
  checkSteps(brief, groups, routines)
}

it('H01 warns the original writer about work_mem', () => verify(briefs.writer, 1, 0))
it('H02 counts an inherited work_mem only once', () => verify(briefs.fresh, 1, 0))
it('H03 separates removed and supported defaults', () => verify(briefs.mixed, 3, 0))
it('H04 keeps three global groups with 60 blockers', () => verify(briefs.bounded, 3, 60))
it('H05 drops the reminder after globals are cleared', () => verify(briefs.routines, 0, 60))
