import { useEffect, useState } from 'react'
import { approvalShortcutFor } from '../../components/keymap'

// useApprovalKeys runs the approval list's verbs (ux-05a win 24): j and k
// move the selection over count cards, and a, r and s call onVerb with the
// verb and the selected index. Keys are ignored while typing, with a
// modifier held, on a held-down repeat of a verb, or while a dialog is
// open, so nothing acts behind a confirm or the shortcuts sheet.

// modalOpen is true while a native dialog or the shortcuts sheet is open.
function modalOpen() {
  return Boolean(document.querySelector(
    'dialog[open], [role="dialog"][aria-modal="true"]:not(dialog)'))
}

export function useApprovalKeys(count, onVerb, initial = 0, focus = '') {
  // A new link or a refresh can change the target without remounting the list.
  // A missing linked request starts unselected until the user moves with j or k.
  const [cursor, setCursor] = useState({ focus, initial, selected: initial, used: false })
  if (cursor.focus !== focus || cursor.initial !== initial) {
    setCursor({ focus, initial, selected: initial, used: false })
  }
  const index = Math.min(cursor.selected, count - 1)
  useEffect(() => {
    const onKey = e => {
      const verb = approvalShortcutFor(e)
      if (!verb || count === 0 || e.defaultPrevented || modalOpen()) return
      if (index < 0 && verb !== 'next' && verb !== 'previous') return
      e.preventDefault()
      let selected = index
      if (verb === 'next') selected = Math.min(index + 1, count - 1)
      else if (verb === 'previous') selected = Math.max(index - 1, 0)
      else if (!e.repeat) onVerb(verb, index)
      setCursor({ focus, initial, selected, used: true })
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [count, index, onVerb, focus, initial])
  return { selected: index, used: cursor.used }
}
