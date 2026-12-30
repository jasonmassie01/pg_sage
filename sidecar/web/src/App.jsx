import { useState, useEffect, useCallback } from 'react'
import { ChangeProgress } from './pages/actions/ChangeProgress'
import { Layout } from './components/Layout'
import { withNavigation } from './lib/navigation'
import { LoginPage } from './pages/LoginPage'
import { LinkSSOPage } from './pages/LinkSSOPage'
import { useAPI } from './hooks/useAPI'
import { useTimeZoneMode } from './lib/time'
import { resolveSelectedDB } from './lib/selectedDatabase'
import { queryDetailParams, queryScopeHash } from './lib/workload'
import { aliasProblem } from './pages/databases/databaseAlias'
import { readPref, writePref } from './lib/storage'
import { TimeRangeProvider } from './context/TimeRangeContext'
import { CommandPalette } from './components/CommandPalette'
import { AuthStoreBanner, AuthStoreRetry } from './components/AuthStoreStatus'
import { isAuthStoreUnavailable } from './lib/authExpiry'
import { LiveEventsProvider } from './hooks/useLiveEvents'
import { ToastProvider } from './components/Toast'
import { signOut } from './pages/users/signOut'
import { renderRoute } from './routeRender'
import { canonicalRoute } from './routes'
import { ForcedPasswordChange } from './pages/users/ForcedPasswordChange'

function savedNavigation(setRoute) {
  return {
    openSavedUpgrade: link => window.location.replace(link),
    replaceSavedUpgrade: link => withNavigation(() => {
      window.history.replaceState(window.history.state, '', link)
      setRoute(getRoute())
    }),
  }
}

// getRoute returns the current hash route. An old path (an alias) is
// replaced in place by its new home, keeping the query, so Back skips it
// (ux-11).
function getRoute() {
  const route = (window.location.hash || '#/').replace('#', '') || '/'
  const normalized = canonicalRoute(route)
  // Keep the legacy report open after reloading its canonical link.
  const canonical = route.startsWith('/review?') ? legacyReportRoute(normalized) : normalized
  if (canonical !== route) {
    window.history.replaceState(window.history.state, '', `#${canonical}`)
  }
  return scopedReviewRoute(canonical)
}

// Grade chips use ?db=. Normalize internally so the page and the header always
// follow the same inventory check, including a later change in the picker.
const checkup = '/advanced/checkup'

function legacyReportRoute(route) {
  const params = new URLSearchParams(route.slice(checkup.length + 1))
  if (params.has('run') || params.has('section') || !params.has('database')) return route
  params.set('section', 'report')
  return checkup + '?' + params.toString()
}

function scopedReviewRoute(route) {
  if (!route.startsWith(checkup + '?')) return route
  const params = new URLSearchParams(route.slice(checkup.length + 1))
  const targets = params.getAll('database').length + params.getAll('db').length
  if (params.has('run') && targets > 1) {
    // Leave the pin unscoped so ReviewPage rejects it without changing the picker.
    params.delete('database')
  } else if (params.getAll('db').length > 1 && !params.has('database')) {
    params.set('database', '')
  } else if (params.has('db') && !params.get('database')) {
    params.set('database', params.get('db'))
  }
  if (!params.has('run') && params.has('db') && !params.has('section')) {
    params.set('section', 'report')
  }
  params.delete('db')
  return checkup + '?' + params.toString()
}

// The normal picker intentionally chooses a sole database on first visit.
// A named link must never borrow it for a read receipt or a decision.
function databaseLinkIssue(route, fleet, selected) {
  const [path] = route.split('?')
  const params = new URLSearchParams(route.slice(path.length + 1))
  const issueLink = path === '/issues' && params.has('id')
  const changeLink = ['/changes', '/agents'].includes(path) &&
    (params.has('database') || params.has('db'))
  const scoped = ['/', checkup, '/ledger', '/database', '/autonomy'].includes(path)
  if (!issueLink && !changeLink && !scoped) return null
  if (params.has('db')) return 'invalid' // Only Review accepts and normalizes this shorthand.
  const names = params.getAll('database')
  const [db] = names
  const review = path === checkup
  // Inbox has its own startup delay and read-only fallback on an inventory outage.
  if (!names.length && (path === '/' || !selected || selected === 'all')) return null
  if (review && db && !fleet.data) return null // Review shows the initial inventory error.
  if (fleet.error || fleet.stale) return 'offline'
  if (fleet.loading || !fleet.data) return 'loading'
  if (!names.length) return null
  // Review rejects invalid record pins with its own explanation.
  if (review && params.has('run') && !db) return null
  if (names.length !== 1 || aliasProblem(db)) return 'invalid'
  const rows = fleet.data.databases
  if (rows === null) return 'missing'
  if (!Array.isArray(rows) || rows.some(row => typeof row?.name !== 'string' || !row.name)) {
    return 'offline'
  }
  if (rows.filter(row => row.name === db).length === 1) return null
  return review && params.has('run') ? 'pin' : 'missing'
}

function PlatformSignInError({ mode, onReload }) {
  return (
    <div role="alert" data-testid="platform-auth-error" className="p-6">
      <h1 className="text-lg font-semibold mb-2">
        {mode === 'databricks_app' ? 'Databricks sign-in required' : 'Unable to verify sign-in'}
      </h1>
      <p className="mb-4">
        {mode === 'databricks_app'
          ? 'Open this app from your Databricks workspace and check that you have access. Reload to try again.'
          : 'Sign-in could not be verified. Reload to try again.'}
      </p>
      <button type="button" onClick={onReload} className="px-4 py-2 rounded"
        style={{ background: 'var(--accent-solid)', color: '#fff' }}>
        Reload
      </button>
    </div>
  )
}

export default function App({ reloadPage = () => window.location.reload() }) {
  const [route, setRoute] = useState(getRoute())
  const [selectedDB, setSelectedDB] = useState(() => readPref('pg_sage_db', 'all'))
  // ux-05d: the header local/UTC choice re-renders the whole page, so every
  // time printed through formatTime follows it.
  useTimeZoneMode()
  const [user, setUser] = useState(null)
  const [logoutError, setLogoutError] = useState(false)
  const [authChecked, setAuthChecked] = useState(false)
  const [authMode, setAuthMode] = useState(null)
  const [authAttempt, setAuthAttempt] = useState(0)
  // apiauth-02: the session store could not answer; the session may be fine.
  const [authStoreDown, setAuthStoreDown] = useState(false)
  const [authDegraded, setAuthDegraded] = useState(false)
  const retryAuth = useCallback(() => setAuthAttempt(attempt => attempt + 1), [])

  useEffect(() => {
    let cancelled = false
    setAuthChecked(false)
    async function checkAuth() {
      let mode = null
      let storeDown = false
      // The public mode endpoint lets an identity failure keep the platform
      // sign-in flow. Browser-supplied identity headers never choose the mode.
      try {
        const response = await fetch('/api/v1/auth/mode', { credentials: 'include' })
        if (response.ok) {
          const data = await response.json()
          if (data.mode === 'session' || data.mode === 'databricks_app') mode = data.mode
        }
      } catch { /* An unknown mode fails closed if identity also fails. */ }
      try {
        const response = await fetch('/api/v1/auth/me', { credentials: 'include' })
        if (response.status === 503) storeDown = await isAuthStoreUnavailable(response)
        if (!response.ok) throw new Error('not authenticated')
        const data = await response.json()
        if (data.auth_mode === 'databricks_app') mode = 'databricks_app'
        if (!cancelled) setUser(data)
        // An authenticated legacy standalone response has no auth_mode.
        if (mode === null) mode = 'session'
      } catch {
        if (!cancelled) setUser(null)
      } finally {
        if (!cancelled) {
          setAuthMode(mode)
          setAuthStoreDown(storeDown)
          setAuthChecked(true)
        }
      }
    }
    checkAuth()
    return () => { cancelled = true }
  }, [authAttempt])

  // A session whose password must change can reach nothing else (apiauth-03).
  const appUser = user && !user.must_change_password ? user : null
  const fleetQuery = useAPI(appUser ? '/api/v1/databases' : null, 30000)
  const { data: fleetData, loading: fleetLoading, error: fleetError,
    refetch: refetchFleet, updatedAt: fleetUpdatedAt } = fleetQuery

  const linkIssue = databaseLinkIssue(route, fleetQuery, selectedDB)
  const routeParams = new URLSearchParams(route.split('?')[1] || '')
  const queryTarget = route.startsWith('/query?') ? queryDetailParams(route, null) : null
  // A rejected query must not change the database for the next task.
  const linkedDatabase = queryTarget
    ? queryTarget.queryid && queryTarget.database : routeParams.get('database')
  // A visible linked database becomes the scope; a link to one the user
  // cannot see falls back to all databases (ux-10b).
  useEffect(() => {
    if (!linkedDatabase || linkIssue || !Array.isArray(fleetData?.databases)) return
    const visible = fleetData.databases.some(db => db.name === linkedDatabase)
    setSelectedDB(visible ? linkedDatabase : 'all')
  }, [linkedDatabase, fleetData, linkIssue])

  useEffect(() => {
    const handler = () => {
      const hash = window.location.hash || '#/'
      if ('#' + route === hash) return
      withNavigation(() => {
        if (window.location.hash !== hash) window.history.replaceState(null, '', hash)
        setRoute(getRoute())
      }, () => window.history.replaceState(window.history.state, '', '#' + route))
    }
    window.addEventListener('hashchange', handler)
    return () => window.removeEventListener('hashchange', handler)
  }, [route])

  // Return to the login screen when any polling request reports the
  // session has expired, instead of leaving stale pages showing 401s.
  useEffect(() => {
    const onExpired = () => { setAuthDegraded(false); setUser(null) }
    window.addEventListener('sage:auth-expired', onExpired)
    return () => window.removeEventListener('sage:auth-expired', onExpired)
  }, [])

  // A session-store outage keeps the user and shows a banner until the
  // next successful API response (apiauth-02).
  useEffect(() => {
    const onDegraded = () => setAuthDegraded(true)
    const onRestored = () => setAuthDegraded(false)
    window.addEventListener('sage:auth-degraded', onDegraded)
    window.addEventListener('sage:auth-restored', onRestored)
    return () => {
      window.removeEventListener('sage:auth-degraded', onDegraded)
      window.removeEventListener('sage:auth-restored', onRestored)
    }
  }, [])

  useEffect(() => {
    writePref('pg_sage_db', selectedDB)
  }, [selectedDB])

  if (!authChecked) return null

  // Hash routes may carry a query (e.g. #/profile?linked=1); match on path.
  const routePath = route.split('?')[0]
  const platformManaged = authMode === 'databricks_app'

  if (!user) {
    // The store could not say whether the session is valid: retry, do not
    // send the operator to a login that fails against the same database.
    if (authStoreDown) return <AuthStoreRetry onRetry={retryAuth} />
    if (authMode !== 'session') return (
      <PlatformSignInError mode={authMode}
        onReload={platformManaged
          // A full navigation lets the Apps ingress renew an expired platform
          // session; retrying fetch alone can remain stuck behind CORS redirects.
          ? reloadPage
          : () => setAuthAttempt(attempt => attempt + 1)} />
    )
    // An admin-issued SSO link is used before the holder can sign in (D7).
    if (routePath === '/link-sso') return <LinkSSOPage />
    return <LoginPage onLogin={u => { setLogoutError(false); setUser(u) }} />
  }

  async function handleLogout() {
    const signedOut = await signOut()
    setLogoutError(!signedOut)
    if (signedOut) setUser(null)
  }
  const signOutFailure = logoutError && (
    <div role="alert" className="p-3" style={{ background: 'var(--bg-card)' }}>
      You are still signed in. Try again.
    </div>
  )

  if (user.must_change_password) {
    return <>{signOutFailure}<ForcedPasswordChange user={user} onLogout={handleLogout}
      onChanged={() => setUser({ ...user, must_change_password: false })} /></>
  }

  // Go may encode an empty slice as null; keep that distinct from an inventory
  // that has not loaded yet so a stale stored scope cannot open a missing DB.
  const databaseInventory = fleetData?.databases === null ? []
    : Array.isArray(fleetData?.databases)
      && fleetData.databases.every(db => typeof db?.name === 'string' && db.name)
      ? fleetData.databases : undefined
  const databases = databaseInventory || []
  const inventoryError = fleetError || (fleetData && databaseInventory === undefined
    ? new Error('Invalid database inventory response') : null)
  const linkedCase = routeParams.get('case')
  const linkedTag = (routeParams.get('tag') || '').trim()
  // Only inventory-known links may change scope. Resolve it before mounting
  // a page so a case never opens an Ask session against the previous DB.
  const linkKnown = databases.some(db => db.name === linkedDatabase)
  const hiddenLink = Boolean(linkedDatabase) && databaseInventory !== undefined && !linkKnown
  // A tag scope (ux-10b) is the fleet narrowed by a tag; a database link wins.
  const scopeTag = linkedDatabase ? '' : linkedTag
  const effectiveDB = scopeTag ? 'all' : resolveSelectedDB(
    linkKnown ? linkedDatabase : linkedDatabase ? 'all' : selectedDB, databaseInventory)
  const fallback = linkIssue ? 'The link was not opened.' : 'Showing all databases.'
  const scopeNotice = hiddenLink
    ? `${linkedDatabase} is not a database you can see. ${fallback}` : ''
  function scopeHash(tag, name) {
    if (routePath === '/query') return queryScopeHash(route, effectiveDB, name, tag)
    const params = new URLSearchParams(route.split('?')[1] || '')
    // A record number in the previous database cannot identify one in the next.
    for (const key of ['database', 'db', 'tag', 'case', 'finding', 'investigation',
      'action', 'queue', 'plan', 'evidence']) params.delete(key)
    if (routePath === checkup) {
      params.delete('run')
      if (params.get('section') === 'report') params.delete('section')
    }
    if (routePath === '/issues') params.delete('id')
    params.delete('registration_id')
    if (params.get('tab') === 'discovered') params.delete('tab')
    if (tag) params.set('tag', tag)
    const query = params.toString()
    return `#${routePath}${query ? `?${query}` : ''}`
  }
  function selectDatabase(name) {
    if (name !== effectiveDB) withNavigation(() => changeDatabase(name))
    else changeDatabase(name)
  }
  function changeDatabase(name) {
    setSelectedDB(name)
    const next = scopeHash('', name)
    if (next !== window.location.hash) window.location.hash = next
    // Apply the new scope and route in the same render, before hashchange.
    setRoute(getRoute())
  }
  function selectTag(tag) {
    withNavigation(() => changeTag(tag))
  }
  function changeTag(tag) {
    setSelectedDB('all')
    window.location.hash = scopeHash(tag)
    setRoute(getRoute())
  }
  const selectedDatabase = effectiveDB === 'all'
    ? null
    : databases.find(db => db.name === effectiveDB)

  const pageState = renderRoute(routePath, {
    route, database: effectiveDB, user, authMode, fleetQuery, fleetData, fleetLoading,
    databases, databaseInventory, inventoryError, refetchFleet, selectDatabase, linkIssue,
    setSelectedDB, selectedDatabase, linkedCase, scopeTag,
    ...savedNavigation(setRoute),
    // Do not infer fleet intent from singleton resolution or an unrecognized link.
    defaultInbox: route === '/' && selectedDB === 'all' && !authDegraded,
  })

  return (
    <LiveEventsProvider>
      <ToastProvider>
        <TimeRangeProvider>
          {signOutFailure}
          {authDegraded && <AuthStoreBanner />}
          <Layout data-testid="app-loaded" databases={databases}
            selectedDB={effectiveDB} selectedTag={scopeTag} onSelectTag={selectTag}
            scopeNotice={scopeNotice}
            onSelectDB={selectDatabase} user={user} authMode={authMode}
            fleetError={inventoryError}
            fleetData={fleetData ? { ...fleetData, databases } : fleetData}
            fleetUpdatedAt={fleetUpdatedAt}
            onFleetChanged={refetchFleet}
            onLogout={platformManaged ? undefined : () => withNavigation(handleLogout)}
            pageTitle={pageState.title}>
            {!inventoryError && !authDegraded && !hiddenLink && !scopeTag &&
              <ChangeProgress route={route} user={user} database={effectiveDB}
                databases={databases} />}
            {pageState.node}
          </Layout>
          <CommandPalette
            databases={databases}
            selectedDB={effectiveDB}
            selectedTag={scopeTag}
            onSelectDB={selectDatabase}
            user={user}
            authMode={authMode}
          />
        </TimeRangeProvider>
      </ToastProvider>
    </LiveEventsProvider>
  )
}
