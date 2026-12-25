import { useEffect, useState, useSyncExternalStore } from 'react'
import { ChevronDown, ChevronRight } from 'lucide-react'
import { GuideStep } from './GuideStep'
import { findRoute } from '../routes'
import { isFirstVisit, markVisited } from '../lib/pageIntro'

// PageIntro offers the "What's here" guide above every signed-in
// page. The first visit opens it when there is room for the first decision
// underneath. Short screens start with the toggle. Phones use inline help.

export const PHONE_QUERY = '(max-width: 767px)'

function subscribePhone(onChange) {
  const query = window.matchMedia?.(PHONE_QUERY)
  if (!query) return () => {}
  query.addEventListener('change', onChange)
  return () => query.removeEventListener('change', onChange)
}

// A browser without matchMedia is treated as wider than a phone.
const isPhone = () => Boolean(window.matchMedia?.(PHONE_QUERY).matches)

// pageKey names the page a route opens: aliases and query strings share it,
// and every unrouted address is one "not-found" page.
function pageKey(route) {
  const match = findRoute(route || '#/')
  return match ? match.id : 'not-found'
}

function firstView(page, phone) {
  const short = window.matchMedia?.('(max-height: 899px)').matches
  // An unseen phone visit may still reveal the guide when widened to a tablet.
  return { page, open: (phone || !short) && isFirstVisit(page) }
}

export function PageIntro({ route, guide, role }) {
  const page = pageKey(route)
  const phone = useSyncExternalStore(subscribePhone, isPhone)
  const [state, setState] = useState(() => firstView(page, phone))
  // A new page starts from its own first-visit rule, not the last page's toggle.
  if (state.page !== page) setState(firstView(page, phone))
  // A page hidden on a phone was not seen, so the visit is not recorded.
  useEffect(() => { if (!phone) markVisited(page) }, [page, phone])

  if (phone) return null
  const open = state.page === page && state.open
  return (
    <section className="page-intro" data-testid="page-intro">
      <button type="button" className="page-intro-toggle" aria-expanded={open}
        aria-controls={open ? 'page-intro-body' : undefined} data-testid="page-intro-toggle"
        onClick={() => setState({ page, open: !open })}>
        {open ? <ChevronDown size={13} aria-hidden="true" />
          : <ChevronRight size={13} aria-hidden="true" />}
        About this page
      </button>
      {open && (
        <aside id="page-intro-body" className="postgres-tab-intro" data-testid="tab-introduction"
          aria-label={`About ${guide.title}`}>
          <h2>About {guide.title}</h2>
          <p>{guide.description}</p>
          <GuideStep id={page} title={guide.title} role={role} />
        </aside>
      )}
    </section>
  )
}
