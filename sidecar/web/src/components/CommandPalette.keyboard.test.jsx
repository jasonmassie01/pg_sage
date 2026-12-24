import { fireEvent, render, screen, within } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { CommandPalette } from './CommandPalette'

// A fleet poll may publish new rows between the same user's key presses.
// Real focus containment and scrolling are covered by keyboard-scope.spec.ts.
const toggle = () => fireEvent.keyDown(window, { key: 'k', ctrlKey: true })
const dialog = () => screen.queryByRole('dialog', { name: 'Command palette' })
const rows = names => names.map(name => ({ name }))

function palette(names = ['cold-01', 'cold-02', 'cold-03'], props = {}) {
  const choose = vi.fn()
  const renderList = dbs => <CommandPalette databases={rows(dbs)} selectedDB="all"
    onSelectDB={choose} user={{ role: 'operator' }} {...props} />
  const view = render(renderList(names))
  toggle()
  const input = screen.getByTestId('command-palette-input')
  const type = text => fireEvent.change(input, { target: { value: text } })
  const key = key => fireEvent.keyDown(input, { key })
  return { input, key, choose, type, refresh: dbs => view.rerender(renderList(dbs)) }
}

afterEach(() => vi.restoreAllMocks())

it('names the focused command, its position and an empty result for keyboard users', () => {
  const { input, type, key, choose } = palette()
  type('cold-')
  key('ArrowDown')
  expect(input).toHaveAccessibleName('Search commands and databases')
  const status = within(dialog()).getByRole('status')
  expect(status).toHaveTextContent('Select database: cold-02')
  expect(status).toHaveTextContent('2 of 3')
  expect(screen.getByTestId('command-db-cold-02')).toHaveAttribute('aria-current', 'true')
  type('unavailable-01328')
  key('ArrowDown')
  key('Enter')
  expect(status).toHaveTextContent('No matches')
  expect(choose).not.toHaveBeenCalled()
  expect(dialog()).toBeVisible()
})

it.each([false, true])('keeps the shown choice across a reorder, explicitly moved = %s', moved => {
  const { type, key, choose, refresh } = palette()
  type('cold-')
  if (moved) key('ArrowDown')
  refresh(['cold-03', 'cold-01', 'cold-02'])
  key('Enter')
  expect(choose.mock.calls).toEqual([[moved ? 'cold-02' : 'cold-01']])
  expect(dialog()).toBeNull()
})

it('rejects a vanished choice and requires a fresh selection', () => {
  const { type, key, choose, refresh } = palette()
  type('cold-')
  key('ArrowDown')
  refresh(['cold-01', 'cold-03'])
  key('Enter')
  expect(choose).not.toHaveBeenCalled()
  expect(within(dialog()).getByRole('status')).toHaveTextContent(/choose again/i)
  key('ArrowDown')
  key('Enter')
  expect(choose.mock.calls).toEqual([['cold-01']])
})

it('does not confuse all databases, the current tag and a database named all', () => {
  const { choose } = palette(['cold-01', 'all'], { selectedTag: 'env=prod' })
  const all = screen.getByTestId('command-db-all')
  expect(all).toHaveTextContent('Select all databases')
  expect(all).not.toHaveTextContent('current')
  fireEvent.click(all)
  expect(choose.mock.calls).toEqual([['all']])
})

it('keeps IME composition separate from a selection', () => {
  const { type, input, choose } = palette()
  type('cold-03')
  fireEvent.keyDown(input, { key: 'Enter', isComposing: true })
  expect(choose).not.toHaveBeenCalled()
  expect(dialog()).toBeVisible()
})

it.each(['native', 'aria', 'owned event'])('does not open over another modal (%s)', kind => {
  render(<>
    <CommandPalette />
    {kind === 'native' && <dialog open>Decision</dialog>}
    {kind === 'aria' && <div role="dialog" aria-modal="true">Decision</div>}
    <button onKeyDown={event => { if (kind === 'owned event') event.preventDefault() }}>
      Open
    </button>
  </>)
  const target = screen.getByRole('button', { name: 'Open' })
  fireEvent.keyDown(target, { key: 'k', ctrlKey: true })
  expect(dialog()).toBeNull()
  fireEvent.keyDown(target, { key: '?' })
  expect(screen.queryByTestId('shortcuts-sheet')).toBeNull()
})

it('still opens when a dialog is closed and restores the previous focus on escape', () => {
  render(<><CommandPalette /><dialog aria-modal="true" /><button>Start</button></>)
  const button = screen.getByRole('button')
  button.focus()
  toggle()
  expect(screen.getByTestId('command-palette-input')).toHaveFocus()
  fireEvent.keyDown(window, { key: 'Escape' })
  expect(button).toHaveFocus()
  expect(dialog()).toBeNull()
})

it('does not infer a database from competing case variants', () => {
  const { type, key, choose } = palette(['SHOP', 'Shop'])
  type('shop')
  key('Enter')
  expect(choose).not.toHaveBeenCalled()
  expect(within(dialog()).getByRole('status')).toHaveTextContent(/several names/i)
  type('Shop')
  key('Enter')
  expect(choose.mock.calls).toEqual([['Shop']])
})

it('keeps the confirmed scope when another command takes focus or the backdrop closes', () => {
  const { input, type, key, choose } = palette(['shop', 'shop-2'])
  type('shop')
  const second = screen.getByTestId('command-db-shop-2')
  fireEvent.focus(second)
  expect(second).toHaveAttribute('aria-current', 'true')
  key('ArrowUp')
  expect(screen.getByTestId('command-db-shop')).toHaveAttribute('aria-current', 'true')
  const last = within(dialog()).getAllByRole('button').at(-1)
  fireEvent.keyDown(input, { key: 'Tab', shiftKey: true })
  expect(last).toHaveFocus()
  expect(last).toHaveAttribute('aria-current', 'true')
  fireEvent.click(dialog())
  expect(choose).not.toHaveBeenCalled()
  expect(dialog()).toBeNull()
})

it('ignores a held Enter on a newly opened palette', () => {
  const { input, type, choose } = palette(['db-1'])
  type('db-1')
  fireEvent.keyDown(input, { key: 'Enter', repeat: true })
  expect(dialog()).toBeVisible()
  expect(choose).not.toHaveBeenCalled()
})

it('selects the unique folded name ahead of an unrelated fuzzy route', () => {
  const { type, choose, key } = palette(['ledger', 'reporting'])
  type('LEDGER')
  expect(screen.getByTestId('command-db-ledger')).toHaveAttribute('aria-current', 'true')
  key('Enter')
  expect(choose.mock.calls).toEqual([['ledger']])
})
