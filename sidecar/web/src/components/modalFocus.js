import { useEffect, useRef } from 'react'

const FOCUSABLE = 'button:not([disabled]), input:not([disabled]), select:not([disabled]), '
  + 'textarea:not([disabled]), a[href], [tabindex]:not([tabindex="-1"])'

// Chromium lets Tab leave a modal <dialog> for the browser UI after its last
// control, so Tab and Shift+Tab wrap inside the dialog (dashboard-10c).
export function wrapTab(el, event) {
  const items = [...el.querySelectorAll(FOCUSABLE)]
  if (items.length === 0) {
    event.preventDefault()
    return
  }
  const first = items[0]
  const last = items[items.length - 1]
  const active = document.activeElement
  const outside = !el.contains(active) || active === el
  if (event.shiftKey && (active === first || outside)) {
    event.preventDefault()
    last.focus()
  } else if (!event.shiftKey && (active === last || outside)) {
    event.preventDefault()
    first.focus()
  }
}

export function focusFirst(el) {
  const target = el.querySelector('[data-autofocus]:not([disabled])')
    || el.querySelector(FOCUSABLE) || el
  target.focus()
}

export function useModal(ref, open) {
  const returnTo = useRef(null)
  useEffect(() => {
    const el = ref.current
    if (!open || !el) return undefined
    returnTo.current = document.activeElement
    if (!el.open) el.showModal()
    focusFirst(el)
    return () => {
      if (el.open) el.close()
      const back = returnTo.current
      returnTo.current = null
      if (back?.isConnected && typeof back.focus === 'function') back.focus()
    }
  }, [ref, open])
}
