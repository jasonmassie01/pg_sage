import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { DatabasePicker } from './DatabasePicker'

// Keyboard and stale-result cases use controlled fetches. The Playwright check drives
// the real filtered header. The companion picker tests exercise failed and aborted reads.
const controls = ['ops', 'Ops', 'north', 'south', 'east', 'west']
const rows = names => names.map(name => ({ name }))
const scope = () => screen.getByRole('combobox', { name: 'Database scope' })
const key = key => fireEvent.keyDown(scope(), { key })
const type = text => fireEvent.change(scope(), { target: { value: text } })
const option = text => screen.findByRole('option', { name: text })
const active = () => document.getElementById(scope().getAttribute('aria-activedescendant'))

function reply(names, total = names.length, next = '') {
  const body = { databases: rows(names), total, next_cursor: next }
  return { ok: true, status: 200, json: async () => body, text: async () => '' }
}

function picker(names = controls, tag = '') {
  const choose = vi.fn()
  const chooseTag = vi.fn()
  const list = names => <DatabasePicker databases={rows(names)} selected="all"
    selectedTag={tag} onSelect={choose} onSelectTag={chooseTag} />
  const view = render(list(names))
  fireEvent.focus(scope())
  return { choose, chooseTag, refresh: names => view.rerender(list(names)) }
}

beforeEach(() => {
  localStorage.clear()
  vi.stubGlobal('fetch', vi.fn(async () => reply(controls)))
})
afterEach(() => vi.unstubAllGlobals())

it('pins a recent name when a different recent database disappears', async () => {
  localStorage.setItem('pg_sage_recent_dbs', JSON.stringify(['north', 'east', 'west']))
  const { choose, refresh } = picker()
  await option('south')
  for (let i = 0; i < 3; i++) key('ArrowDown')
  expect(active()).toHaveTextContent('east')
  refresh([...controls.filter(name => name !== 'north'), 'orders'])
  expect(active()).toHaveTextContent('east')
  key('Enter')
  expect(choose.mock.calls).toEqual([['east']])
})

it('does not select a search row after the inventory no longer contains it', async () => {
  const { choose, refresh } = picker()
  await option('ops')
  key('ArrowDown')
  key('ArrowDown')
  refresh([...controls.slice(1), 'orders'])
  key('Enter')
  expect(choose).not.toHaveBeenCalled()
  expect(screen.getByRole('status')).toHaveTextContent(/choose again/i)
  expect(scope()).toHaveAttribute('aria-expanded', 'true')
  expect(localStorage.getItem('pg_sage_recent_dbs')).toBeNull()
})

it('rejects a case-folded collision and accepts the exact-case name', async () => {
  const { choose } = picker()
  type('OPS')
  await option('ops')
  key('Enter')
  expect(choose).not.toHaveBeenCalled()
  type('Ops')
  await option('Ops')
  key('Enter')
  expect(choose.mock.calls).toEqual([['Ops']])
})

it('requires a complete search before inferring a single partial result', async () => {
  globalThis.fetch = vi.fn(async () => reply(['ops'], 2, 'next'))
  const { choose } = picker()
  type('op')
  await option('Load more')
  key('Enter')
  expect(choose).not.toHaveBeenCalled()
  expect(scope()).toHaveAttribute('aria-expanded', 'true')
})

it('pressing Enter twice on load more cannot pick a newly appended database', async () => {
  let send
  globalThis.fetch = vi.fn(url => url.includes('cursor=')
    ? new Promise(resolve => { send = resolve })
    : Promise.resolve(reply(['north'], 2, 'next')))
  const { choose } = picker()
  await option('Load more')
  for (let i = 0; i < 3; i++) key('ArrowDown')
  expect(active()).toHaveTextContent('Load more')
  key('Enter')
  await act(async () => send(reply(['south'], 2)))
  await option('south')
  key('Enter')
  expect(choose).not.toHaveBeenCalled()
  expect(screen.getByRole('listbox')).toBeVisible()
  key('ArrowDown')
  expect(active()).toHaveTextContent('south')
  key('Enter')
  expect(choose.mock.calls).toEqual([['south']])
})

it('keeps a literal tag-like alias distinct from a tag in a plain selector', () => {
  const alias = 'tag:tier=prod'
  const { choose, chooseTag } = picker(['north', alias], 'tier=prod')
  expect(scope().selectedOptions[0].textContent).toBe(alias)
  const literal = screen.getByRole('option', { name: 'Database · ' + alias })
  fireEvent.change(scope(), { target: { value: literal.value } })
  expect(choose.mock.calls).toEqual([[alias]])
  expect(chooseTag).not.toHaveBeenCalled()
})

it('asks the user to pick a tag or an available database with the same text', async () => {
  const alias = 'tag:tier=prod'
  const { choose, chooseTag } = picker([...controls, alias])
  type(alias)
  await option('north')
  key('Enter')
  expect(chooseTag).not.toHaveBeenCalled()
  fireEvent.click(await option('Database · ' + alias))
  expect(choose.mock.calls).toEqual([[alias]])
})

it('does not silently choose the only non-recent result on an empty query', async () => {
  localStorage.setItem('pg_sage_recent_dbs', JSON.stringify(controls.slice(0, 5)))
  const { choose } = picker()
  await option('west')
  key('Enter')
  expect(choose).not.toHaveBeenCalled()
  expect(scope()).toHaveAttribute('aria-expanded', 'true')
})

it('prevents implicit selection during composition or an uncompleted search', async () => {
  const { choose } = picker()
  type('north')
  key('Enter')
  expect(choose).not.toHaveBeenCalled()
  await waitFor(() => expect(screen.getByRole('option', { name: 'north' })).toBeVisible())
  fireEvent.keyDown(scope(), { key: 'Enter', isComposing: true })
  expect(choose).not.toHaveBeenCalled()
})

it('lets the user reopen with a click, an arrow or Enter after dismissal', async () => {
  const { choose } = picker()
  await option('north')
  for (const event of ['click', 'ArrowUp', 'Enter']) {
    key('Escape')
    expect(scope()).toHaveAttribute('aria-expanded', 'false')
    if (event === 'click') fireEvent.click(scope())
    else key(event)
    expect(await option('north')).toBeVisible()
  }
  expect(choose).not.toHaveBeenCalled()
})

it('marks removed databases unavailable and skips them with the arrows', async () => {
  globalThis.fetch = vi.fn(async () => reply(['gone', 'north', 'east', 'east']))
  const { choose } = picker()
  const gone = await option('gone')
  expect(gone).toHaveAttribute('aria-disabled', 'true')
  expect(gone).toHaveTextContent(/unavailable/i)
  fireEvent.click(gone)
  expect(choose).not.toHaveBeenCalled()
  key('ArrowDown')
  key('ArrowDown')
  expect(active()).toHaveTextContent('north')
  key('ArrowUp')
  expect(active()).toHaveTextContent('All databases')
  expect(screen.getAllByRole('option', { name: 'east' })).toHaveLength(1)
  expect(choose).not.toHaveBeenCalled()
})

it('restores a selected scope without opening a search on return from a modal', async () => {
  picker()
  await option('north')
  const modal = render(<dialog open>Help</dialog>)
  fireEvent.blur(scope())
  modal.unmount()
  fireEvent.focus(scope())
  expect(scope()).toHaveValue('All databases')
  expect(scope()).toHaveAttribute('aria-expanded', 'false')
  fireEvent.click(scope())
  expect(await option('east')).toBeVisible()
})

it('does not widen scope to a tag on a repeated Enter', async () => {
  const { choose, chooseTag } = picker()
  type('tag:environment=qa')
  await option('north')
  fireEvent.keyDown(scope(), { key: 'Enter', repeat: true })
  expect(chooseTag).not.toHaveBeenCalled()
  expect(choose).not.toHaveBeenCalled()
  key('Enter')
  expect(chooseTag.mock.calls).toEqual([['environment=qa']])
})

it('restores the exact tag option and ignores invalid small-fleet changes', () => {
  const { choose, chooseTag } = picker(['north', 'tag:'], 'tier=prod')
  expect(scope()).toHaveValue('tag:tier=prod')
  fireEvent.change(scope(), { target: { value: 'missing' } })
  expect(choose).not.toHaveBeenCalled()
  fireEvent.change(scope(), { target: { value: 'tag:' } })
  expect(choose.mock.calls).toEqual([['tag:']])
  expect(chooseTag).not.toHaveBeenCalled()
})

it('keeps tag selection visibly unavailable if a consumer only supports a database', async () => {
  const choose = vi.fn()
  render(<DatabasePicker databases={rows(controls)} selected="east" onSelect={choose} />)
  fireEvent.focus(scope())
  type('tag:tier=prod')
  const tag = await option('All databases tagged tier=prod')
  expect(tag).toHaveAttribute('aria-disabled', 'true')
  expect(tag).toHaveTextContent(/unavailable/i)
  key('Enter')
  expect(scope()).toHaveAttribute('aria-expanded', 'true')
  expect(choose).not.toHaveBeenCalled()
  const row = await option('east')
  expect(fireEvent.mouseDown(row)).toBe(false)
  fireEvent.click(row)
  expect(choose.mock.calls).toEqual([['east']])
})

it('uses one complete partial match and preserves the full restored name', async () => {
  globalThis.fetch = vi.fn(async () => reply(['ops']))
  const { choose } = picker()
  type('op')
  await option('ops')
  key('Enter')
  expect(choose.mock.calls).toEqual([['ops']])
})

it('keeps tag-like aliases identifiable after selection', () => {
  const alias = 'tag:region=west'
  render(<DatabasePicker databases={rows([...controls, alias])} selected={alias}
    onSelect={vi.fn()} />)
  expect(scope()).toHaveValue('Database · ' + alias)
  expect(scope()).toHaveAttribute('title', 'Database · ' + alias)
})
