import { useState } from 'react'
import { ChevronDown } from 'lucide-react'
import { paletteRoutes, routeHref, routeLabel } from '../../routes'
import { readPref, writePref } from '../../lib/storage'

function NavHeading({ children }) {
  return (
    <div
      className="px-3 mt-4 mb-1"
      style={{
        fontSize: '13px',
        textTransform: 'uppercase',
        letterSpacing: '0.08em',
        color: 'var(--text-secondary)',
      }}>
      {children}
    </div>
  )
}

function NavLink({ route, active, pending }) {
  const Icon = route.icon
  return (
    <a
      href={routeHref(route)}
      aria-current={active ? 'page' : undefined}
      data-testid={route.testId}
      title={route.hint}
      className={`sage-nav-link flex items-center gap-2 px-3 min-h-11 py-2 rounded text-sm${active ? ' sage-nav-link-active' : ''}`}
      style={{
        color: active
          ? 'var(--accent)' : 'var(--text-secondary)',
        background: active
          ? 'var(--bg-hover)' : 'transparent',
      }}>
      <Icon size={16} />
      {routeLabel(route)}
      {route.id === 'inbox' && pending && (
        <span data-testid="nav-badge"
          title={pending.title}
          className="ml-auto px-1.5 py-0.5 rounded-full text-xs"
          style={{
            background: 'var(--red-solid)',
            color: '#fff',
            fontSize: '0.65rem',
            lineHeight: 1,
          }}>
          {pending.text}
        </span>
      )}
    </a>
  )
}

// CollapsibleNav is a nav group the viewer can fold (Advanced).
// Layout keeps the open state so the desktop sidebar and the mobile drawer
// share it.
function CollapsibleNav({ group, activeId, pending, open, onToggle }) {
  const listId = `${group.id}-navigation`
  return (
    <div>
      <button type="button" aria-expanded={open} aria-controls={open ? listId : undefined}
        onClick={onToggle}
        className="mt-3 flex w-full items-center gap-2 rounded px-3 py-2 text-sm"
        style={{ color: 'var(--text-secondary)' }}>
        <ChevronDown size={16} aria-hidden="true"
          style={{ transform: open ? 'rotate(180deg)' : 'none' }} />
        {group.heading}
      </button>
      {open && (
        <div id={listId} className="ml-3 border-l pl-2" style={{ borderColor: 'var(--border)' }}>
          {group.routes.map(route => (
            <NavLink key={route.id} route={route} active={route.id === activeId}
              pending={pending} />
          ))}
        </div>
      )}
    </div>
  )
}

// Keep the role-gated route list as the source for both compact navigation
// and search. Databases is everyone’s scoped inventory. Fleet edits stay
// behind the admin gate. Other roles get their visible permission page.
export function SideNav({ user, platformManaged, activeId, pending }) {
  const visible = paletteRoutes(user, platformManaged)
  const primary = ['inbox', 'cases', 'actions', 'ask', 'inventory',
    user?.role === 'admin' ? 'settings' : 'autonomy']
  const daily = primary.map(id => visible.find(r => r.id === id)).filter(Boolean)
  const group = {
    id: 'advanced', heading: 'Advanced',
    routes: visible.filter(r => r.navGroup && !daily.includes(r)),
  }
  const collapsed = useCollapsedGroups(group.routes.some(r => r.id === activeId))
  if (!daily.length) return null
  return <>
    <div>
      <NavHeading>Operate</NavHeading>
      {daily.map(r => <NavLink key={r.id} route={r} active={activeId === r.id} pending={pending} />)}
    </div>
    {group.routes.length > 0 && <CollapsibleNav group={group} activeId={activeId} pending={pending}
      open={collapsed.isOpen(group)} onToggle={() => collapsed.toggle(group)} />}
  </>
}

const navPrefKey = group => `pg_sage_nav_${group.id}`

// storedOpen is the viewer's last choice for a collapsible group: true,
// false, or null when they made none (or storage is unavailable).
function storedOpen(group) {
  const value = readPref(navPrefKey(group), '')
  if (value === 'open') return true
  if (value === 'closed') return false
  return null
}

// useCollapsedGroups: a collapsible group is open when the viewer last
// opened it, or, before any choice, when the current page is in it. The
// choice persists per browser (lib/storage.js); blocked storage keeps it
// for this page view only.
function useCollapsedGroups(active) {
  const [choices, setChoices] = useState({})
  const choice = group => (group.id in choices ? choices[group.id] : storedOpen(group))
  const isOpen = group => choice(group) ?? active
  const toggle = group => {
    const next = !isOpen(group)
    writePref(navPrefKey(group), next ? 'open' : 'closed')
    setChoices(prev => ({ ...prev, [group.id]: next }))
  }
  return { isOpen, toggle }
}
