import { useEffect, useLayoutEffect, useRef, useState } from 'react'
import { useModal, wrapTab } from './modalFocus'
import { Search } from 'lucide-react'
import { paletteRoutes, routeHref, routeLabel } from '../routes'
import { PALETTE_KEY, isTyping, shortcutFor } from './keymap'
import { ShortcutsSheet } from './ShortcutsSheet'
import { databaseNames } from './DatabasePickerLabels'

function score(query, text) {
  if (!query) return 1
  const q = query.toLowerCase()
  const t = text.toLowerCase()
  if (t.includes(q)) return 2 + (t.startsWith(q) ? 1 : 0)
  let qi = 0
  for (let i = 0; i < t.length && qi < q.length; i++) {
    if (t[i] === q[qi]) qi++
  }
  return qi === q.length ? 1 : 0
}

// buildCommands lists the routes the user can see (from the route
// registry), the database scopes and the shortcuts sheet.
function buildCommands({ databases, selectedDB, selectedTag, onSelectDB, user, authMode }) {
  const names = databaseNames(databases)
  const scope = !selectedTag && names.has(selectedDB)
    ? '?database=' + encodeURIComponent(selectedDB) : ''
  const navCommands = paletteRoutes(user, authMode === 'databricks_app')
    .map(route => ({
      id: route.testId,
      label: `Go to ${routeLabel(route)}`,
      hint: route.hint,
      keywords: (route.aliases || []).map(path => 'Go to ' + path.slice(1)).join(' '),
      run: () => {
        const scoped = ['inbox', 'ledger', 'review'].includes(route.id)
        window.location.hash = routeHref(route) + (scoped ? scope : '')
      },
    }))
  const dbCommands = [...names].map(name => ({
    id: `db-${name}`,
    label: `Select database: ${name}`,
    hint: selectedDB === name ? 'current' : 'switch',
    run: () => onSelectDB?.(name),
  }))
  const allDbCmd = {
    id: 'db-all',
    label: 'Select all databases',
    hint: selectedTag ? 'clear tag' : selectedDB === 'all' ? 'current' : 'overview',
    run: () => onSelectDB?.('all'),
  }
  const helpCmd = {
    id: 'help',
    label: 'Keyboard shortcuts',
    hint: `${PALETTE_KEY} command palette, ? help`,
    opens: 'shortcuts',
  }
  return [...navCommands, allDbCmd, ...dbCommands, helpCmd]
}

// CommandPalette owns the global shortcuts: the palette (Ctrl/Cmd+K) and
// the shortcuts sheet (?). mode is null, 'palette' or 'shortcuts'.
export function CommandPalette({
  databases = [], selectedDB, selectedTag, onSelectDB, user, authMode = user?.auth_mode,
}) {
  const [mode, setMode] = useState(null)

  useEffect(() => {
    const onKey = e => {
      if (e.defaultPrevented || e.isComposing || e.repeat) return
      if (!mode && document.querySelector(
        'dialog[open], [role="dialog"][aria-modal="true"]:not(dialog)')) return
      const shortcut = shortcutFor(e)
      if (shortcut === 'palette') {
        e.preventDefault()
        setMode(mode === 'palette' ? null : 'palette')
      } else if (shortcut === 'close' && mode) {
        setMode(null)
      } else if (shortcut === 'shortcuts' && !mode && !isTyping(e.target)) {
        e.preventDefault()
        setMode('shortcuts')
      }
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [mode])

  if (mode === 'shortcuts') return <ShortcutsSheet onClose={() => setMode(null)} />
  if (mode !== 'palette') return null
  return (
    <PaletteDialog
      commands={buildCommands({ databases, selectedDB, selectedTag, onSelectDB, user, authMode })}
      onDone={next => setMode(next || null)} />
  )
}

function matches(commands, query) {
  return commands
    .map(c => ({ c, s: score(query, [c.label, c.hint, c.keywords].join(' ')) }))
    .filter(x => x.s > 0)
    .sort((a, b) => b.s - a.s)
    .map(x => x.c)
}

function firstChoice(ranked, text) {
  const exact = `db-${text}`
  const names = ranked.filter(c => c.id.toLowerCase() === exact.toLowerCase())
  if (names.some(c => c.id === exact)) return exact
  if (names.length > 1) return null
  return names[0]?.id || ranked[0]?.id
}

// Pin the initial result as well as explicitly highlighted results. Recomputing
// the first result on a fleet poll could make Enter choose another database.
function PaletteDialog({ commands, onDone }) {
  const [query, setQuery] = useState('')
  const [choice, setChoice] = useState(commands[0]?.id)
  const ranked = matches(commands, query)
  const index = ranked.findIndex(c => c.id === choice)
  const edit = value => {
    setQuery(value)
    setChoice(firstChoice(matches(commands, value), value))
  }
  const pick = cmd => {
    if (!cmd) return
    cmd.run?.()
    onDone(cmd.opens)
  }
  const onKeyDown = e => {
    if (e.nativeEvent.isComposing || e.defaultPrevented) return
    const shortcut = shortcutFor(e)
    if (shortcut === 'move') {
      e.preventDefault()
      const step = e.key === 'ArrowDown' ? 1 : -1
      const next = Math.max(0, Math.min(index + step, ranked.length - 1))
      setChoice(ranked[next]?.id)
    } else if (shortcut === 'run') {
      e.preventDefault()
      if (!e.repeat) pick(ranked[index])
    }
  }

  return (
    <PaletteFrame onClose={() => onDone(null)}>
      <div className="flex items-center gap-2 p-3"
        style={{ borderBottom: '1px solid var(--border)' }}>
        <Search size={16} style={{ color: 'var(--text-secondary)' }} />
        <input data-autofocus data-testid="command-palette-input" value={query}
          aria-label="Search commands and databases" onChange={e => edit(e.target.value)}
          onKeyDown={onKeyDown} placeholder="Search commands and databases"
          className="min-w-0 flex-1 bg-transparent outline-none text-sm"
          style={{ color: 'var(--text-primary)' }} />
        <span className="text-xs px-1.5 py-0.5 rounded"
          style={{ background: 'var(--bg-hover)', color: 'var(--text-secondary)' }}>Esc</span>
      </div>
      <CommandResults ranked={ranked} index={index} ambiguous={choice === null}
        onFocus={setChoice} onPick={pick} />
    </PaletteFrame>
  )
}

function PaletteFrame({ onClose, children }) {
  const ref = useRef(null)
  useModal(ref, true)
  return (
    <dialog ref={ref} data-testid="command-palette" aria-modal="true"
      aria-label="Command palette" onClick={onClose} onCancel={onClose}
      onKeyDown={e => { if (e.key === 'Tab') wrapTab(e.currentTarget, e) }}
      className="fixed inset-0 border-0 m-0 backdrop:bg-black/50"
      style={{
        background: 'transparent', color: 'var(--text-primary)', padding: '12dvh 8px 0',
        maxWidth: 'none', maxHeight: 'none', width: '100%', height: '100%',
      }}>
      <div onClick={e => e.stopPropagation()} className="rounded mx-auto"
        style={{
          width: '100%', maxWidth: 560, background: 'var(--bg-card)',
          border: '1px solid var(--border)', boxShadow: '0 10px 40px rgba(0,0,0,0.5)',
          maxHeight: '76dvh', display: 'flex', flexDirection: 'column',
        }}>
        {children}
      </div>
    </dialog>
  )
}

function CommandResults({ ranked, index, ambiguous, onFocus, onPick }) {
  const row = useRef(null)
  const current = ranked[index]
  useLayoutEffect(() => {
    row.current?.scrollIntoView?.({ block: 'nearest' })
  }, [index, current?.id])

  const position = `${index + 1} of ${ranked.length}`
  const instruction = ambiguous ? 'Several names match. Use the arrows to choose one.'
    : 'Results changed. Use the arrows to choose again.'
  const empty = ranked.length ? instruction : 'No matches'
  return (
    <>
      <div className="overflow-auto">
        {ranked.map((c, i) => (
          <button key={c.id} type="button" data-testid={`command-${c.id}`}
            ref={i === index ? row : null} aria-current={i === index ? 'true' : undefined}
            onFocus={() => onFocus(c.id)} onClick={() => onPick(c)}
            className="w-full flex items-center justify-between gap-2 px-3 py-2 text-sm text-left"
            style={{
              scrollMarginBlock: 8, transition: 'none',
              borderInlineStart: '3px solid ' + (i === index ? 'var(--accent)' : 'transparent'),
              background: i === index ? 'var(--bg-hover)' : 'transparent',
              color: i === index ? 'var(--accent)' : 'var(--text-primary)',
            }}>
            <span className="min-w-0 [overflow-wrap:anywhere]">{c.label}</span>
            <span className="shrink-0 text-xs" style={{ color: 'var(--text-secondary)' }}>
              {c.hint}
            </span>
          </button>
        ))}
      </div>
      <p role="status" aria-atomic="true" className="text-xs px-3 py-2"
        style={{ borderTop: '1px solid var(--border)', color: 'var(--text-secondary)' }}>
        {current ? <>
          <span className="sr-only">{current.label} · {current.hint} · </span>
          {position}<span aria-hidden="true"> · ↑ ↓ Move · Enter to choose</span>
        </> : empty}
      </p>
    </>
  )
}
