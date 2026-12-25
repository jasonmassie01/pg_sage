import { useEffect, useState } from 'react'
import { Dialog } from '../../components/Dialog'

export function DraftGuard({ count, onDiscard }) {
  const [pending, setPending] = useState(null)
  useEffect(() => {
    if (!count) return undefined
    function warn(event) {
      event.preventDefault()
      event.returnValue = true
    }
    function hold(event) {
      if (typeof event.detail !== 'function') return
      event.preventDefault()
      setPending(() => event.detail)
    }
    window.addEventListener('beforeunload', warn)
    window.addEventListener('sage:before-navigation', hold)
    return () => {
      window.removeEventListener('beforeunload', warn)
      window.removeEventListener('sage:before-navigation', hold)
    }
  }, [count])
  if (!count) return null
  return <>
    <p role="status">{count} unsaved {count === 1 ? 'change' : 'changes'} across settings tabs.</p>
    <Dialog open={!!pending} title="Leave settings?" onClose={() => setPending(null)}>
      <p>This discards {count} unsaved {count === 1 ? 'change' : 'changes'}.</p>
      <div className="flex flex-wrap gap-4 mt-4">
        <button type="button" data-autofocus className="border rounded px-3 min-h-11"
          onClick={() => setPending(null)}>Stay here</button>
        <button type="button" className="underline min-h-11" onClick={() => {
          onDiscard()
          setPending(null)
          pending()
        }}>Drop them</button>
      </div>
    </Dialog>
  </>
}
