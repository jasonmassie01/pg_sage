import { useEffect, useId, useRef } from 'react'
import { focusFirst, useModal, wrapTab } from './modalFocus'

// Dialog is the dashboard's standard modal (dashboard-10). It is a native <dialog>
// opened with showModal(), so the browser contains focus and makes the page
// behind it inert. It is named by its title, takes focus on open, returns
// focus to the element that opened it, and cannot be closed while busy.

// useBusyFocus keeps keyboard focus in the dialog across a busy spell
// (dashboard-14). A busy dialog disables the control that was pressed, and
// the browser then drops focus to the page; when busy ends (an error shown
// in the dialog, say), focus goes back to that control, or to the first one.
function useBusyFocus(ref, open, busy) {
  const lastFocused = useRef(null)
  useEffect(() => {
    const el = ref.current
    if (!open || busy || !el) return
    const active = document.activeElement
    if (el.contains(active) && active !== el) return
    const back = lastFocused.current
    if (back?.isConnected && el.contains(back) && !back.disabled) back.focus()
    else focusFirst(el)
  }, [ref, open, busy])
  return event => {
    if (event.target !== event.currentTarget) lastFocused.current = event.target
  }
}

export function Dialog({
  open, title, onClose, busy = false, testId, children, width = 480, role, describedBy,
}) {
  const ref = useRef(null)
  const titleId = useId()
  useModal(ref, open)
  const onFocus = useBusyFocus(ref, open, busy)

  const requestClose = event => {
    event.preventDefault()
    if (!busy) onClose()
  }
  const onKeyDown = event => {
    if (event.key === 'Escape') requestClose(event)
    else if (event.key === 'Tab' && ref.current) wrapTab(ref.current, event)
  }

  return (
    <dialog ref={ref} role={role} aria-modal="true" aria-labelledby={titleId}
      aria-describedby={describedBy}
      data-testid={testId} onCancel={requestClose} onKeyDown={onKeyDown} onFocus={onFocus}
      tabIndex={-1} className="m-auto rounded-lg p-0 backdrop:bg-black/60"
      style={{
        width: `min(${width}px, calc(100vw - 32px))`,
        background: 'var(--bg-card)',
        color: 'var(--text-primary)',
        border: '1px solid var(--border)',
      }}>
      {open && (
        <div className="p-5 space-y-4">
          <h2 id={titleId} className="text-base font-semibold"
            style={{ color: 'var(--text-primary)' }}>
            {title}
          </h2>
          {children}
        </div>
      )}
    </dialog>
  )
}
