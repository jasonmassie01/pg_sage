import { useId, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { useDatabaseSearch } from '../hooks/useDatabaseSearch'
import { parseTagScope, pushRecent, readRecent } from '../lib/fleetScope'
import { databaseLabel, databaseNames } from './DatabasePickerLabels'

// A fleet search can change between ArrowDown and Enter. Store the option's
// type and exact identity. Position is only a hint for moving past a page.
const control = {
  background: 'var(--bg-hover)',
  color: 'var(--text-primary)',
  border: '1px solid var(--border)',
}
const muted = { color: 'var(--text-secondary)' }

function scopeLabel(selected, selectedTag) {
  if (selectedTag) return `tag:${selectedTag}`
  return !selected || selected === 'all' ? 'All databases' : databaseLabel(selected)
}

function buildOptions(query, inventory, recent, search, canTag) {
  const tag = parseTagScope(query)
  const options = [{ kind: 'all', value: 'all', label: 'All databases' }]
  const seen = new Set(['all'])
  const add = (name, group) => {
    if (seen.has(name)) return
    seen.add(name)
    options.push({ kind: 'db', value: name, label: databaseLabel(name),
      group, disabled: !inventory.has(name) })
  }
  if (tag) {
    options.push({ kind: 'tag', value: tag, label: `All databases tagged ${tag}`,
      disabled: !canTag })
    // The server's tag filter cannot also search for a literal name.
    const literal = query.trim().toLowerCase()
    for (const name of inventory) if (name.toLowerCase() === literal) add(name, 'literal')
  }
  if (!query.trim()) {
    for (const name of recent) if (inventory.has(name)) add(name, 'recent')
  }
  for (const row of search.rows) add(row.name)
  if (search.next) options.push({ kind: 'more', value: search.next, label: 'Load more' })
  return options
}

// Enter without an explicit choice can infer a unique answer only. A tag and
// a literal alias with the same spelling always require an explicit choice.
function enterTarget({ options, query, search }) {
  const text = query.trim()
  if (!text || search.error) return
  const tag = options.find(o => o.kind === 'tag')
  if (tag) return options.some(o => o.group === 'literal') ? undefined : tag
  if (search.loading) return
  const dbs = options.filter(o => o.kind === 'db')
  const exact = dbs.find(o => o.value === text)
  if (exact) return exact
  if (search.next || search.total > search.rows.length) return
  const folded = dbs.filter(o => o.value.toLowerCase() === text.toLowerCase())
  if (folded.length === 1) return folded[0]
  return dbs.length === 1 ? dbs[0] : undefined
}

function useComboboxState({ databases, onSelect, onSelectTag }) {
  const [open, setOpen] = useState(false)
  const [query, setQuery] = useState('')
  const [cursor, setCursor] = useState(null)
  const [recent, setRecent] = useState(readRecent)
  const tag = parseTagScope(query)
  const search = useDatabaseSearch({ open, q: tag ? '' : query.trim(), tag: tag || '' })
  const inventory = useMemo(() => databaseNames(databases), [databases])
  const options = buildOptions(query, inventory, recent, search, typeof onSelectTag === 'function')
  const active = options.findIndex(o => !o.disabled && o.kind === cursor?.kind &&
    o.value === cursor.value)
  function edit(value, expanded = true) {
    setOpen(expanded)
    setQuery(value)
    setCursor(null)
  }
  function choose(option) {
    if (!option || option.disabled) return
    if (option.kind === 'more') return search.loadMore()
    edit('', false)
    if (option.kind === 'tag') return onSelectTag(option.value)
    if (option.kind === 'db') setRecent(pushRecent(option.value))
    onSelect(option.value)
  }
  function move(step) {
    const paged = active < 0 && cursor?.kind === 'more'
    const from = paged ? cursor.index - (step > 0 ? 1 : 0) : active
    for (let i = Math.max(0, from + step); i >= 0 && i < options.length; i += step) {
      if (!options[i].disabled) {
        setCursor({ ...options[i], index: i })
        return
      }
    }
  }
  return { open, query, active, cursor, options, search, choose, edit, move }
}

function onKey(event, box) {
  if (event.nativeEvent.isComposing || event.defaultPrevented) return
  if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
    event.preventDefault()
    if (!box.open) return box.edit('')
    box.move(event.key === 'ArrowDown' ? 1 : -1)
  } else if (event.key === 'Enter') {
    event.preventDefault()
    if (event.repeat) return
    if (!box.open) return box.edit('')
    box.choose(box.cursor ? box.options[box.active] : enterTarget(box))
  } else if (event.key === 'Escape') {
    box.edit('', false)
  }
}

export function ScopeCombobox({ databases, selected, selectedTag, onSelect, onSelectTag,
  ...rest }) {
  const base = `scope-${useId().replace(/[^A-Za-z0-9_-]/g, '')}`
  const box = useComboboxState({ databases, onSelect, onSelectTag })
  const optionID = i => `${base}-opt-${i}`
  const label = scopeLabel(selected, selectedTag)
  const returning = useRef(false)
  function onBlur() {
    // Restoring focus after the palette must show the new scope. Opening
    // another search here would replace the chosen name with a blank field.
    returning.current = Boolean(document.querySelector('dialog[open]'))
    box.edit('', false)
  }
  function onFocus(event) {
    if (returning.current) event.currentTarget.select()
    else box.edit('')
    returning.current = false
  }
  return (
    <div className="relative w-full md:w-auto">
      <input type="text" role="combobox" aria-label="Database scope"
        aria-expanded={box.open} aria-controls={box.open ? `${base}-list` : undefined}
        aria-autocomplete="list"
        aria-activedescendant={box.open && box.active >= 0 ? optionID(box.active) : undefined}
        value={box.open ? box.query : label} title={box.open ? undefined : label}
        placeholder="Database or tag:key=value" autoComplete="off" spellCheck={false}
        onFocus={onFocus} onBlur={onBlur} onClick={() => { if (!box.open) box.edit('') }}
        onChange={e => box.edit(e.target.value)} onKeyDown={e => onKey(e, box)}
        {...rest} className="px-3 py-1.5 rounded text-sm w-full md:w-52" style={control} />
      {box.open && <ScopeList id={`${base}-list`} box={box} optionID={optionID} />}
    </div>
  )
}

function ScopeOption({ option, index, box, optionID }) {
  const selected = index === box.active
  const ref = useRef(null)
  useLayoutEffect(() => {
    if (selected) ref.current?.scrollIntoView?.({ block: 'nearest' })
  }, [selected, index])
  return (
    <div ref={ref} id={optionID(index)} role="option" aria-selected={selected}
      aria-disabled={option.disabled || undefined}
      onClick={() => box.choose(option)}
      className="px-3 py-2 text-sm [overflow-wrap:anywhere]"
      style={{ background: selected ? 'var(--bg-hover)' : 'transparent', scrollMarginBlock: 8,
        borderInlineStart: '3px solid ' + (selected ? 'var(--accent)' : 'transparent'),
        color: selected ? 'var(--accent)' : 'var(--text-primary)',
        cursor: option.disabled ? 'not-allowed' : 'pointer',
        fontStyle: option.kind === 'more' ? 'italic' : 'normal' }}>
      {option.label}
      {option.disabled && <span className="text-xs" style={muted} aria-hidden="true">
        {' '}· Unavailable
      </span>}
    </div>
  )
}

function ScopeList({ id, box, optionID }) {
  const { options, search, query } = box
  const indexed = options.map((option, index) => ({ option, index }))
  const recent = indexed.filter(o => o.option.group === 'recent')
  const render = ({ option, index }) => (
    <ScopeOption key={`${option.kind}-${option.value}`} option={option} index={index}
      box={box} optionID={optionID} />
  )
  const shown = search.rows.length
  return (
    <div id={id} role="listbox" aria-label="Database scopes"
      onMouseDown={e => e.preventDefault()}
      className="absolute right-0 z-50 mt-1 w-full md:w-80 max-h-80 overflow-y-auto rounded border"
      style={{ background: 'var(--bg-card)', borderColor: 'var(--border)' }}>
      {indexed.filter(o => ['all', 'tag'].includes(o.option.kind)).map(render)}
      {recent.length > 0 && (
        <div role="group" aria-label="Recent">
          <div className="px-3 pt-1 text-xs uppercase" style={muted}>Recent</div>
          {recent.map(render)}
        </div>
      )}
      {indexed.filter(o => o.option.kind === 'db' && o.option.group !== 'recent').map(render)}
      {search.error ? (
        <div role="alert" className="px-3 py-1 text-xs" style={{ color: 'var(--red)' }}>
          Search failed: {search.error.message}. The scope is unchanged.
        </div>
      ) : <ScopeStatus box={box} shown={shown} query={query} />}
      {search.total > shown && (
        <div className="px-3 py-1 text-xs" style={muted}>{shown} of {search.total} shown</div>
      )}
      {indexed.filter(o => o.option.kind === 'more').map(render)}
    </div>
  )
}

function ScopeStatus({ box, shown, query }) {
  const ambiguous = box.options.some(o => o.group === 'literal')
  let message
  if (box.cursor && box.active < 0) message = 'The list changed. Use the arrows to choose again.'
  else if (ambiguous) message = 'Choose the database or the tag with the arrows.'
  else if (!box.search.loading && !shown && query.trim()) message = 'No database matches'
  return message && <div role="status" className="px-3 py-1 text-xs" style={muted}>{message}</div>
}
