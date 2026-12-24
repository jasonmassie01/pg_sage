import { useEffect, useRef } from 'react'
import { useModal, wrapTab } from './modalFocus'
import { shortcutFor } from './keymap'

function labelFor({ selectedDB, selectedTag, fleetData, databases, error }) {
  if (error) return 'Check database selection'
  if (!fleetData) return 'Loading databases'
  if (!databases?.length) return 'No databases'
  if (selectedTag) return `Tag · ${selectedTag}`
  if (!selectedDB || selectedDB === 'all') return 'All databases'
  return databases.some(db => db.name === selectedDB)
    ? `Database · ${selectedDB}` : 'Check database selection'
}

export function NavigationScope({ role, ...props }) {
  return <div data-testid="navigation-scope" className="mb-2 border-y py-2 px-2 text-sm"
    style={{ borderColor: 'var(--border)', overflowWrap: 'anywhere' }}>
    <p className="text-xs" style={{ color: 'var(--text-secondary)' }}>
      Current scope{role && ` · ${role}`}</p>
    <strong>{labelFor(props)}</strong>
  </div>
}

function useDrawerDismiss(setOpen) {
  useEffect(() => {
    const desktop = window.matchMedia?.('(min-width: 48rem)')
    const previous = document.body.style.overflow
    const close = () => setOpen(false)
    const resize = () => {
      if (!desktop.matches) return
      close()
      requestAnimationFrame(() => {
        const nav = document.querySelector('nav[aria-label="Main navigation"]')
        const target = nav?.querySelector('[aria-current="page"]') || nav?.querySelector('a')
        target?.focus()
      })
    }
    document.body.style.overflow = 'hidden'
    window.addEventListener('hashchange', close)
    desktop?.addEventListener('change', resize)
    return () => {
      document.body.style.overflow = previous
      window.removeEventListener('hashchange', close)
      desktop?.removeEventListener('change', resize)
    }
  }, [setOpen])
}

// Render exactly one copy of the sidebar. A native modal makes the page
// underneath inert, including any approval buttons that just appeared.
export function NavigationDrawer({ children, setOpen }) {
  const ref = useRef(null)
  useModal(ref, true)
  useDrawerDismiss(setOpen)
  const close = () => setOpen(false)
  const onKey = event => {
    if (event.key === 'Tab') wrapTab(ref.current, event)
    if (event.key === 'Escape' || shortcutFor(event) === 'palette') event.preventDefault()
    if (event.key === 'Escape') close()
    event.stopPropagation()
  }
  const choose = event => {
    if (event.target.closest('a[href]') && !event.defaultPrevented && !event.ctrlKey &&
      !event.metaKey && !event.shiftKey && !event.altKey) close()
  }
  return <dialog ref={ref} aria-modal="true" aria-label="Navigation"
    onKeyDown={onKey} onCancel={close} tabIndex={-1}
    className="fixed inset-0 m-0 h-full w-full max-w-none max-h-none border-0 bg-transparent p-0"
    style={{ color: 'var(--text-primary)' }}>
    <div data-testid="sidebar-overlay" className="absolute inset-0 bg-black/50" onClick={close} />
    <nav aria-label="Mobile navigation" data-testid="sidebar-drawer"
      className="sage-sidebar relative flex h-full flex-col gap-1 border-r" onClick={choose}
      style={{ width: 'min(20rem, 88vw)', borderColor: 'var(--border)' }}>
      {children}
    </nav>
  </dialog>
}
