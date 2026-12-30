/* eslint-disable react-refresh/only-export-components */
import { createContext, useContext, useRef, useState, useEffect, useLayoutEffect } from 'react'
import { LogOut, Menu, X } from 'lucide-react'
import { NavigationDrawer, NavigationScope } from './NavigationDrawer'
import { DatabasePicker } from './DatabasePicker'
import { EmergencyStopControl } from './EmergencyStopControl'
import { useAPI } from '../hooks/useAPI'
import { useLiveRefetch } from '../hooks/useLiveEvents'
import { useLiveStatus } from '../hooks/liveEventsContext'
import { FreshnessIndicator } from './FreshnessIndicator'
import { TimeRangePicker } from './TimeRangePicker'
import { TimeZoneToggle } from './TimeZoneToggle'
import { HeaderTrustBadge } from './HeaderTrustBadge'
import { StatusStrip } from './StatusStrip'
import { PageIntro } from './PageIntro'
import { PageHelp } from './PageHelp'
import { pageGuide } from './pageGuide'
import { MonitoringContext } from './MonitoringContext'
import { periodicScope } from '../pages/inbox/visitSummary'
import { PageErrorBoundary } from './PageErrorBoundary'
import { SecretsPostureBanner } from './SecretsPostureBanner'
import { findRoute } from '../routes'
import { inboxBadge } from '../lib/inbox'
import { SideNav } from './frame/SideNav'

const PendingActionsContext = createContext({ refetch: () => {} })

export function usePendingActionsRefetch() {
  return useContext(PendingActionsContext).refetch
}

// inboxCountURL is the inbox count of the selected database, or of the
// fleet in the all-databases view (ux-01b: the one nav badge).
function inboxCountURL(selectedDB) {
  const base = '/api/v1/inbox/count?attention=true'
  return selectedDB && selectedDB !== 'all'
    ? `${base}&database=${encodeURIComponent(selectedDB)}` : base
}

// ScopeEmpty stands in for the scope picker before any database exists;
// only an admin can open the Fleet page to add one.
function ScopeEmpty({ isAdmin, periodic }) {
  return (
    <span data-testid="scope-empty" className="text-sm"
      style={{ color: 'var(--text-secondary)' }}>
      {periodic ? 'No continuous monitoring yet.' : 'No databases yet.'}{' '}
      {isAdmin
        ? <a href="#/manage-databases" className="underline"
          style={{ color: 'var(--accent)' }}>Add a database</a>
        : 'Ask an admin to add one.'}
    </span>
  )
}

// App owns the one /api/v1/databases poll: fleetData is its result (null
// until the first load) and onFleetChanged refetches it.
export function Layout({
  children, databases, selectedDB, onSelectDB, selectedTag = '', onSelectTag, scopeNotice,
  user, authMode = user?.auth_mode, fleetData, fleetUpdatedAt, fleetError,
  onFleetChanged, onLogout, pageTitle,
  ...rest
}) {
  const hash = (window.location.hash || '#/').split('?')[0]
  const heading = useRef(null)
  const previous = useRef(hash)
  useEffect(() => {
    if (previous.current !== hash && !document.querySelector('dialog[open]')) {
      heading.current?.focus()
    }
    previous.current = hash
  }, [hash])
  const incident = ['act_now', 'unreachable'].includes(fleetData?.home?.state) ||
    new URLSearchParams(window.location.hash.split('?')[1]).get('source') === 'incident'
  const canReviewActions =
    user?.role === 'admin' || user?.role === 'operator'
  const { data: countData, refetch: refetchPending } = useAPI(
    canReviewActions ? inboxCountURL(selectedDB) : null, 30000,
  )
  // The Inbox badge counts every decision waiting on a person in the
  // selected database, or in the fleet (ux-01b); Actions keeps no badge.
  // It refetches on any database's action events and when a page decides
  // something; a hidden tab refreshes it when shown.
  useLiveRefetch(['actions'], refetchPending)
  // No event type of its own: the stop state and the health of the header are
  // read again when the tab has been without its stream (UI-08).
  useLiveRefetch([], onFleetChanged)
  const pending = inboxBadge(countData)
  const liveStatus = useLiveStatus()
  const emergencyStopped =
    fleetData?.summary?.emergency_stopped === true

  const isAdmin = user?.role === 'admin'
  const platformManaged = authMode === 'databricks_app'
  const activeRoute = findRoute(hash)
  const headerTitle = pageTitle || activeRoute?.title || 'pg_sage'
  const guide = pageGuide(hash, { pageTitle, authMode })
  const linkedPlan = activeRoute?.id === 'actions' &&
    new URLSearchParams(window.location.hash.split('?')[1]).has('plan')
  // Each tab names its page for the tab list and screen readers (dashboard-10).
  // The tab and the page must announce the same destination on first paint.
  useLayoutEffect(() => {
    document.title = headerTitle === 'pg_sage' ? 'pg_sage' : `${headerTitle} · pg_sage`
  }, [headerTitle])
  const [drawerOpen, setDrawerOpen] = useState(false)

  const navContent = (
    <>
      <div className="sage-brand">
        <a href="#/" className="sage-brand-home" aria-label="pg_sage home">
          <span className="sage-brand-mark" aria-hidden="true">pg<span>_</span></span>
          <span className="sage-brand-name">pg_sage</span>
        </a>
        <button
          type="button"
          aria-label="Close navigation"
          data-autofocus
          data-testid="sidebar-close"
          onClick={() => setDrawerOpen(false)}
          className="md:hidden p-3 rounded"
          style={{ color: 'var(--text-secondary)' }}>
          <X size={18} />
        </button>
      </div>

      {drawerOpen && <NavigationScope selectedDB={selectedDB} selectedTag={selectedTag}
        databases={databases} fleetData={fleetData} error={fleetError || scopeNotice}
        role={user?.role} />}

      <SideNav user={user} platformManaged={platformManaged}
        activeId={activeRoute?.id} pending={pending} />

      <div
        className="sage-account mt-auto pt-4"
        style={{ borderTop: '1px solid var(--border)' }}>
        {user && (
          <a
            href="#/profile"
            title="Account and SSO"
            className="block px-3 py-1 text-xs mb-2"
            data-testid="user-email"
            style={{ color: 'var(--text-secondary)' }}>
            {user.email}
            <span className="ml-1 opacity-60">
              ({user.role})
            </span>
          </a>
        )}
        {onLogout && (
          <button
            onClick={onLogout}
            data-testid="sign-out-button"
            className="flex items-center gap-2 px-3 py-2 rounded text-sm w-full"
            style={{ color: 'var(--text-secondary)' }}>
            <LogOut size={16} />
            Sign Out
          </button>
        )}
      </div>
    </>
  )

  return (
    <div className="sage-shell flex h-screen min-w-0 overflow-hidden" {...rest}>
      <button type="button" className="sage-skip"
        onClick={() => document.getElementById('operator-content')?.focus()}>
        Skip to content
      </button>
      {drawerOpen ? (
        <NavigationDrawer setOpen={setDrawerOpen}>{navContent}</NavigationDrawer>
      ) : (
        <nav data-testid="sidebar-desktop" aria-label="Main navigation"
          className="sage-sidebar hidden md:flex w-56 flex-shrink-0 border-r flex-col p-4 gap-1"
          style={{ background: 'var(--bg-card)', borderColor: 'var(--border)' }}>
          {navContent}
        </nav>
      )}

      <main className="sage-main flex-1 overflow-auto min-w-0" id="main-content">
        <header data-scoped-plan={linkedPlan || undefined}
          className="sage-header flex items-center justify-between gap-2
            px-3 md:px-4 py-3 md:py-4 border-b"
          style={{ borderColor: 'var(--border)' }}>
          <div className="flex items-center gap-2 min-w-0 w-full md:w-auto">
            <button
              type="button"
              aria-label="Open navigation"
              aria-haspopup="dialog" aria-expanded={drawerOpen}
              data-testid="sidebar-open"
              onClick={() => setDrawerOpen(true)}
              className="md:hidden p-2.5 rounded flex-shrink-0"
              style={{
                color: 'var(--text-primary)',
                border: '1px solid var(--border)',
              }}>
              <Menu size={18} />
            </button>
            <div className="min-w-0 flex-1">
              <h1 ref={heading} tabIndex={-1}
              className="text-base md:text-lg font-semibold truncate"
              style={{ color: 'var(--text-primary)' }}>
              {headerTitle}
              </h1>
            </div>
            <PageHelp key={hash} id={activeRoute?.id} title={headerTitle} guide={guide}
              role={user?.role} />
          </div>
          <div className="flex items-center gap-1.5 md:gap-3
            flex-wrap justify-end min-w-0">
            <FreshnessIndicator status={liveStatus} updatedAt={fleetUpdatedAt} />
            <EmergencyStopControl
              user={user}
              inventoryError={fleetError}
              scopeNotice={scopeNotice}
              onSelectDB={onSelectDB}
              selectedTag={selectedTag}
              databases={fleetData?.databases || []}
              selectedDB={selectedDB}
              canControl={canReviewActions}
              summaryStopped={emergencyStopped}
              fleetStop={fleetData?.summary}
              onChanged={onFleetChanged}
            />
            <HeaderTrustBadge rows={fleetData?.databases} selectedDB={selectedDB} />
            {activeRoute?.usesTimeRange && !linkedPlan && (
              <TimeRangePicker label={activeRoute.timeRangeLabel} />
            )}
            <TimeZoneToggle />
            <DatabasePicker
              data-testid="database-picker"
              periodic={activeRoute?.id === 'upgrade' ||
                (activeRoute?.id === 'inbox' && periodicScope(user, fleetData, 1))}
              databases={databases}
              selected={selectedDB}
              selectedTag={selectedTag}
              onSelect={onSelectDB}
              onSelectTag={onSelectTag}
            />
            {fleetData && !fleetError && databases?.length === 0 && (
              <ScopeEmpty isAdmin={isAdmin} periodic={periodicScope(user, fleetData, 0)} />
            )}
          </div>
        </header>
        <div className="sage-content p-3 md:p-6" id="operator-content" tabIndex={-1}>
          {/* A page render error stays here; the header and nav survive. */}
          <PageErrorBoundary resetKey={window.location.hash || '#/'}>
            <StatusStrip admin={isAdmin} data={fleetData} error={fleetError || scopeNotice}
              database={selectedDB} tag={selectedTag} home={activeRoute?.id === 'inbox'} />
            <SecretsPostureBanner isAdmin={isAdmin} />
            {scopeNotice && (
              <p role="status" data-testid="scope-notice" className="mb-4 text-sm"
                style={{ color: 'var(--amber, #f0a54a)' }}>{scopeNotice}</p>
            )}
            <MonitoringContext database={selectedDB} fleetData={fleetData}
              error={fleetError} user={user} compact={linkedPlan}
              inspect={activeRoute?.id === 'database'} />
            {!incident && <PageIntro route={hash} guide={guide} role={user?.role} />}
            <PendingActionsContext.Provider
              value={{ refetch: refetchPending }}>
              {children}
            </PendingActionsContext.Provider>
          </PageErrorBoundary>
        </div>
      </main>
    </div>
  )
}
