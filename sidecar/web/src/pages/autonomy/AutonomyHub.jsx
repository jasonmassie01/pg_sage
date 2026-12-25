import { useRef, useState } from 'react'
import { TrustPage } from '../TrustPage'
import { AutonomyPage } from '../AutonomyPage'
import { ShadowModePage } from '../ShadowModePage'
import { routeParam } from '../../routes'

// One Autonomy page (ux-06b, decision D6). Two pages used to approve the
// same promotions; now one does, in order: each class's sentence on the
// one scale (watches only, asks first, acts then tells you, acts in the
// window) with why and the path to the next level; the waiting
// promotions with the one Approve; the ledger's history, downgrades,
// bench and game days, collapsed; and the shadow ledger, moved here from
// Settings General. #/trust and #/advanced/autonomy are aliases; the
// latter redirects to #/autonomy?section=history, which opens the history
// section (ux-11).

const strong = { color: 'var(--text-primary)' }
const card = { background: 'var(--bg-card)', borderColor: 'var(--border)' }

function currentRoute(route) {
  return route ?? (typeof window === 'undefined' ? '' : window.location.hash)
}

// opensHistory: the history section starts open for its old path or for
// section=history.
function opensHistory(route) {
  const raw = currentRoute(route)
  const path = String(raw || '').replace(/^#/, '').split('?')[0]
  return path === '/advanced/autonomy' || routeParam(raw, 'section') === 'history'
}

export function AutonomyHub({ database, user, route, onSelectDatabase }) {
  const history = useRef(null)
  function openHistory() {
    history.current.open = true
    history.current.querySelector('summary').focus()
    history.current.scrollIntoView?.({ block: 'start' })
  }
  return (
    <section className="autonomy-hub space-y-4" data-testid="autonomy-hub">
      <TrustPage database={database} user={user} onSelectDatabase={onSelectDatabase}
        onHistory={openHistory} />
      <Section sectionRef={history} testId="autonomy-history"
        title="History, downgrades, bench and game days"
        initiallyOpen={opensHistory(route)}>
        <AutonomyPage database={database} user={user} embedded />
      </Section>
      <Section testId="autonomy-shadow" title="Shadow ledger" initiallyOpen={false}>
        <ShadowModePage database={database} />
      </Section>
    </section>
  )
}

// Section is a collapsed section that mounts its content (and its reads)
// only once opened.
function Section({ testId, title, initiallyOpen, sectionRef, children }) {
  const [open, setOpen] = useState(initiallyOpen)
  return (
    <details ref={sectionRef}
      className="rounded border p-3" style={card} data-testid={testId} open={open}
      onToggle={e => setOpen(e.currentTarget.open)}>
      <summary className="cursor-pointer text-sm font-semibold" style={strong}>
        {title}
      </summary>
      {open && <div className="mt-3">{children}</div>}
    </details>
  )
}
