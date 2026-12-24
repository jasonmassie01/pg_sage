import { useEffect, useState } from 'react'
import { PHONE_QUERY } from './PageIntro'
import { CircleHelp } from 'lucide-react'
import { Dialog } from './Dialog'
import { GuideStep } from './GuideStep'

export function PageHelp({ id, title, guide, role }) {
  const [open, setOpen] = useState(false)
  useEffect(() => {
    if (!open) return undefined
    const small = window.matchMedia?.(PHONE_QUERY)
    if (!small) return undefined
    const resize = () => { if (!small.matches) setOpen(false) }
    small.addEventListener('change', resize)
    return () => small.removeEventListener('change', resize)
  }, [open])
  const label = 'Help for ' + title
  return <div className="md:hidden shrink-0">
    <button type="button" aria-label={label} aria-haspopup="dialog"
      className="min-h-10 flex gap-1.5 items-center text-sm px-2 rounded"
      style={{ color: 'var(--accent)' }} onClick={() => setOpen(true)}>
      <CircleHelp size={17} aria-hidden="true" /> Help
    </button>
    {open && <Dialog open title={label} onClose={() => setOpen(false)}>
      <p className="text-sm" style={{ color: 'var(--text-secondary)' }}>{guide.description}</p>
      <GuideStep id={id} title={title} role={role} />
      <button type="button" className="min-h-10 px-3 border rounded text-sm"
        onClick={() => setOpen(false)}>Close help</button>
    </Dialog>}
  </div>
}
