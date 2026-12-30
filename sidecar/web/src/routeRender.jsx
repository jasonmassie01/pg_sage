/* eslint-disable react-refresh/only-export-components */
import { lazy, Suspense } from 'react'
import { settingsTabFromRoute } from './pages/settings/useSettingsConfig'
import { InboxPage } from './pages/InboxPage'
import { aliasProblem } from './pages/databases/databaseAlias'
import { Inventory } from './pages/databases/Inventory'
import { HomeSetup } from './components/setup/HomeSetup'
import { FirstLookPanel } from './components/onboarding/FirstLookPanel'
import { DigestCard } from './components/DigestCard'
import { TokenBudgetBanner } from './components/TokenBudgetBanner'
import { allowsRole, findRoute, routeParam } from './routes'
import { NeedsOneDatabase } from './components/NeedsOneDatabase'

// Keep the Inbox available with the shell. Secondary routes load only after
// access and scope checks. A tab left open across an upgrade may reference an
// old asset. Offer a deliberate reload without replaying the user's action.
function ViewUnavailable() {
  return <section role="alert" data-testid="view-unavailable" className="space-y-3">
    <h2 className="font-semibold">Could not load this page</h2>
    <p>Check your connection. A newer version may also be available.
      Reload to reopen this address, or return to your Inbox.</p>
    <button type="button" className="rounded border px-3 py-2"
      onClick={() => window.location.reload()}>Reload page</button>
    <a href="#/" className="ml-4 underline">Go to Inbox</a>
  </section>
}

function page(load, name) {
  return lazy(async () => {
    try {
      const module = await load()
      return { default: module[name] }
    } catch (error) {
      // Keep infrastructure URLs and raw loader errors out of the UI.
      console.error('Unable to load page module', name, error?.name)
      return { default: ViewUnavailable }
    }
  })
}

const IssueReader = page(() => import('./pages/cases/IssueReader'), 'IssueReader')
const IssuesByPriority = page(() => import('./pages/cases/IssuesByPriority'), 'IssuesByPriority')
const CasesPage = page(() => import('./pages/CasesPage'), 'CasesPage')
const Actions = page(() => import('./pages/Actions'), 'Actions')
const DatabasePage = page(() => import('./pages/DatabasePage'), 'DatabasePage')
const UpgradePage = page(() => import('./pages/UpgradePage'), 'UpgradePage')
const MigrationPage = page(() => import('./pages/MigrationCheckPage'), 'MigrationCheckPage')
const SettingsPage = page(() => import('./pages/SettingsPage'), 'SettingsPage')
const UsersPage = page(() => import('./pages/UsersPage'), 'UsersPage')
const ProfilePage = page(() => import('./pages/ProfilePage'), 'ProfilePage')
const NotificationsPage = page(() => import('./pages/NotificationsPage'), 'NotificationsPage')
const DatabasesPage = page(() => import('./pages/DatabasesPage'), 'DatabasesPage')
const LedgerPage = page(() => import('./pages/LedgerPage'), 'LedgerPage')
const SLOsPage = page(() => import('./pages/SLOsPage'), 'SLOsPage')
const Breakroom = page(() => import('./components/PostgresMeme'), 'PostgresMeme')
const RunbooksPage = page(() => import('./pages/RunbooksPage'), 'RunbooksPage')
const AutonomyHub = page(() => import('./pages/autonomy/AutonomyHub'), 'AutonomyHub')
const FactsPage = page(() => import('./pages/FactsPage'), 'FactsPage')
const AskPage = page(() => import('./pages/AskPage'), 'AskPage')
const AgentsHub = page(() => import('./pages/agents/AgentsHub'), 'AgentsHub')
const QueriesPage = page(() => import('./pages/QueriesPage'), 'QueriesPage')
const QueryDetailPage = page(() => import('./pages/QueryDetailPage'), 'QueryDetailPage')
const ReviewPage = page(() => import('./pages/ReviewPage'), 'ReviewPage')

// TAG_SCOPED_ROUTES read a header tag scope (?tag=, ux-10b); every other
// page asks for one database instead of showing the whole fleet as if it
// were the tag.
const TAG_SCOPED_ROUTES = new Set(['databases'])

// routeRender.jsx renders the page for a route of the registry in routes.js
// (dashboard-06). RENDERERS has one entry per signed-in route id.

function AccessDenied() {
  return (
    <div data-testid="access-denied" className="rounded p-5"
      style={{
        background: 'var(--bg-card)',
        border: '1px solid var(--border)',
      }}>
      <h2 className="text-lg font-semibold mb-2"
        style={{ color: 'var(--text-primary)' }}>
        Access denied
      </h2>
      <p className="text-sm" style={{ color: 'var(--text-secondary)' }}>
        You do not have permission to open this page.
      </p>
    </div>
  )
}

function NotFound() {
  return (
    <div data-testid="not-found" className="rounded p-5"
      style={{
        background: 'var(--bg-card)',
        border: '1px solid var(--border)',
      }}>
      <h2 className="text-lg font-semibold mb-2"
        style={{ color: 'var(--text-primary)' }}>
        Page not found
      </h2>
      <p className="text-sm" style={{ color: 'var(--text-secondary)' }}>
        This pg_sage route does not exist.
      </p>
      <a href="#/" className="inline-block mt-4 text-sm underline"
        style={{ color: 'var(--accent)' }}>
        Go to Inbox
      </a>
    </div>
  )
}

function PlatformProtocolUnavailable({ agents = false }) {
  return (
    <div className="rounded p-5"
      data-testid={agents ? 'databricks-agents-unavailable' : 'databricks-mcp-unavailable'}
      style={{ background: 'var(--bg-card)', border: '1px solid var(--border)' }}>
      <h2 className="text-lg font-semibold mb-2" style={{ color: 'var(--text-primary)' }}>
        {agents ? 'Agent governance unavailable' : 'MCP tokens unavailable'}
      </h2>
      <p className="text-sm" style={{ color: 'var(--text-secondary)' }}>
        Agent governance, MCP connections and separate agent tokens are unavailable
        in this Databricks-managed deployment. Use Databricks sign-in to access the
        pg_sage dashboard and authenticated user APIs.
      </p>
      <a href="#/" className="inline-block mt-4 text-sm underline"
        style={{ color: 'var(--accent)' }}>
        Go to Inbox
      </a>
    </div>
  )
}

// CASE_SOURCES are the issue sources a link may open Issues on; the old
// Forecasts, Query hints, Schema health and Incidents views link here.
const CASE_SOURCES = new Set(['forecast', 'query_hint', 'schema_health', 'incident'])

const cases = ctx => {
  const params = new URLSearchParams(ctx.route.split('?')[1])
  if (params.has('id')) {
    const single = params.getAll('id').length === 1 && params.getAll('database').length === 1 &&
      !['case', 'finding', 'investigation'].some(key => params.has(key))
    return <IssueReader user={ctx.user} database={ctx.database} id={single ? params.get('id') : null} />
  }
  if (params.get('view') === 'priorities' &&
    !['case', 'finding', 'investigation', 'source', 'finding_source'].some(key => params.has(key))) {
    return <IssuesByPriority database={ctx.database} key={ctx.database} />
  }
  const source = routeParam(ctx.route, 'source')
  return <CasesPage key={ctx.route} database={ctx.database} user={ctx.user}
    initialSource={CASE_SOURCES.has(source) ? source : undefined} />
}
const actions = ctx => <>
  {!routeParam(ctx.route, 'plan') &&
    <a className="underline text-sm inline-flex items-center min-h-11"
      href="#/advanced/migration-check">Check a migration before you run it</a>}
  <Actions database={ctx.database} user={ctx.user} fleetData={ctx.fleetData}
    inventoryPending={ctx.databaseInventory === undefined} inventoryError={ctx.inventoryError}
    onRetryInventory={ctx.refetchFleet} />
</>
const profile = ctx => <ProfilePage user={ctx.user} authMode={ctx.authMode} />

function visitID(route = '') {
  const params = new URLSearchParams(route.slice(route.indexOf('?') + 1))
  const ids = params.getAll('registration_id')
  if (!ids.length) return ''
  const tabs = params.getAll('tab')
  if (ids.length !== 1 || tabs.length !== 1 || tabs[0] !== 'discovered') return null
  if ([...params.keys()].some(key => key !== 'tab' && key !== 'registration_id')) return null
  return ids[0] || null
}

// ctx: route (the full hash route), database (the effective scope), user,
// authMode, fleetQuery, fleetData, databases, the Ask inventory fields,
// selectDatabase, setSelectedDB, selectedDatabase and linkedCase.
export const RENDERERS = Object.freeze({
  // With a connected fleet, put urgent work before optional setup steps.
  inbox: ctx => (
    <HomeSetup database={ctx.database} user={ctx.user} authMode={ctx.authMode}
      fleet={ctx.fleetQuery} onSelectDatabase={ctx.selectDatabase}
      renderInbox={(zero, blockQuiet, context) =>
        <InboxPage database={ctx.database} user={ctx.user}
          blockQuiet={blockQuiet} afterLead={context}
          inventory={ctx.fleetQuery} defaultInbox={ctx.defaultInbox} visitsOnly={zero} />}>
      <FirstLookPanel database={ctx.database} user={ctx.user}
        onSelectDatabase={ctx.selectDatabase} />
      <TokenBudgetBanner canReset={ctx.user?.role === 'admin'} />
      <DigestCard database={ctx.database} />
    </HomeSetup>
  ),
  setup: ctx => <HomeSetup database={ctx.database} user={ctx.user} authMode={ctx.authMode}
    explicitSetup fleet={ctx.fleetQuery} onSelectDatabase={ctx.selectDatabase} />,
  cases: ctx => cases(ctx),
  actions,
  ledger: ctx => (
    <LedgerPage key={ctx.route} database={ctx.database} user={ctx.user} route={ctx.route} />
  ),
  review: ctx => <ReviewPage route={ctx.route} database={ctx.database} user={ctx.user}
    inventoryPending={ctx.databaseInventory === undefined} inventoryError={ctx.inventoryError}
    onRetryInventory={ctx.refetchFleet} />,
  queries: ctx => <QueriesPage database={ctx.database} />,
  query: ctx => <QueryDetailPage route={ctx.route} database={ctx.database} />,
  slos: ctx => <SLOsPage database={ctx.database} user={ctx.user} />,
  facts: ctx => <FactsPage database={ctx.database} user={ctx.user} />,
  ask: ctx => (
    <AskPage database={ctx.database} user={ctx.user} caseId={ctx.linkedCase}
      databases={ctx.databaseInventory} databaseLoading={ctx.fleetLoading}
      databaseError={ctx.inventoryError} onRetryDatabase={ctx.refetchFleet}
      onSelectDatabase={ctx.selectDatabase} />
  ),
  upgrade: ctx => <UpgradePage database={ctx.database} openSaved={ctx.openSavedUpgrade}
    databases={ctx.databaseInventory} inventoryError={ctx.inventoryError}
    retryInventory={ctx.refetchFleet} />,
  'upgrade-history': ctx => <UpgradePage savedOnly database={ctx.database}
    route={ctx.route} openSaved={ctx.openSavedUpgrade} replaceSaved={ctx.replaceSavedUpgrade}
    databases={ctx.inventoryError ? [] : ctx.databaseInventory} />,
  migration: ctx => <MigrationPage key={ctx.database} database={ctx.database}
    databases={ctx.inventoryError ? [] : ctx.databaseInventory} />,
  inventory: ctx => <Inventory fleet={ctx.fleetQuery} admin={ctx.user?.role === 'admin'} />,
  databases: ctx => (
    <DatabasesPage key={ctx.route} onSelectDatabase={ctx.setSelectedDB} scopeTag={ctx.scopeTag}
      registrationID={visitID(ctx.route)}
      database={ctx.database} fleet={ctx.fleetQuery}
      initialTab={routeParam(ctx.route, 'tab')} />
  ),
  users: ctx => <UsersPage currentUser={ctx.user} authMode={ctx.authMode} />,
  notifications: ctx => {
    const params = new URLSearchParams(ctx.route.split('?')[1] || '')
    const tab = params.get('tab') || ''
    // ux-09b: ?mute=<db>&class=<class> opens the mute dialog filled in.
    const muteLink = params.get('mute')
      ? { database: params.get('mute'), class: params.get('class') || '' } : null
    return <NotificationsPage key={`${tab}/${params.get('mute') || ''}`} user={ctx.user}
      database={ctx.database} initialTab={tab} muteLink={muteLink} />
  },
  settings: ctx => (
    <SettingsPage key={JSON.stringify([ctx.database, ctx.selectedDatabase?.registration_key])}
      database={ctx.database} user={ctx.user}
      linkedTab={settingsTabFromRoute(ctx.route)} section={routeParam(ctx.route, 'section')}
      databaseId={ctx.selectedDatabase?.id || ctx.selectedDatabase?.database_id} />
  ),
  agents: ctx => (
    <AgentsHub key={ctx.route} user={ctx.user} databases={ctx.databases.map(d => d.name)}
      link={{ id: routeParam(ctx.route, 'agent'), database: routeParam(ctx.route, 'database'),
        request: routeParam(ctx.route, 'request') }}
      initialTab={routeParam(ctx.route, 'tab')} />
  ),
  breakroom: () => <Breakroom />,
  runbooks: ctx => <RunbooksPage database={ctx.database} user={ctx.user} />,
  autonomy: ctx => (
    <AutonomyHub key={ctx.route} database={ctx.database} user={ctx.user} route={ctx.route}
      onSelectDatabase={ctx.selectDatabase} />
  ),
  database: ctx => <DatabasePage database={ctx.database} user={ctx.user}
    fleetQuery={ctx.fleetQuery}
    databaseId={ctx.selectedDatabase?.id || ctx.selectedDatabase?.database_id} />,
  profile,
  login: profile,
})

// renderRoute returns the header title and page for a hash path. Unknown
// paths render Not found; a standalone-only page in a platform-managed
// deployment explains why it is unavailable; a role the route does not
// allow renders Access denied (the API enforces the same role).
export function renderRoute(path, ctx) {
  const route = findRoute(path)
  if (!route) return { title: 'Not found', node: <NotFound /> }
  if (route.standaloneOnly && ctx.authMode === 'databricks_app') {
    return { title: route.title,
      node: <PlatformProtocolUnavailable
        agents={routeParam(ctx.route, 'tab') !== 'tokens'} /> }
  }
  if (!allowsRole(route, ctx.user)) return { title: 'Access denied', node: <AccessDenied /> }
  if (ctx.scopeTag && !TAG_SCOPED_ROUTES.has(route.id)) {
    return { title: route.title,
      node: <NeedsOneDatabase tag={ctx.scopeTag} isAdmin={ctx.user?.role === 'admin'}
        onShowAll={() => ctx.selectDatabase('all')} /> }
  }
  if (ctx.linkIssue) return { title: route.title,
    node: <DatabaseLinkUnavailable path={path} issue={ctx.linkIssue} retry={ctx.refetchFleet}
      rows={ctx.databases} plan={path === '/changes' && routeParam(ctx.route, 'plan')} /> }
  const waiting = <p role="status" data-testid="view-loading">Loading {route.title}…</p>
  const node = <Suspense key={route.id} fallback={waiting}>
    {RENDERERS[route.id](ctx)}
  </Suspense>
  return { title: route.title, node }
}

function DatabaseLinkUnavailable({ issue, retry, rows, path, plan }) {
  if (issue === 'loading') return <p role="status">Checking database access…</p>
  if (issue === 'pin') return <p role="alert">
    Invalid investigation link. Open the review for this database.</p>
  const sole = issue !== 'offline' && rows?.length === 1 ? rows[0]?.name : null
  return <section role="alert" className="space-y-2" data-testid="database-link-unavailable">
    <p>{issue === 'offline'
      ? 'Database inventory unavailable. Retry before opening this link.'
      : 'This link does not identify one visible database. Choose a database in the header.'}</p>
    {plan && <p>The linked database is unavailable.{' '}
      <a className="inline-flex min-h-11 items-center underline" href="#/changes?tab=plans">
        Open the plan list
      </a>
    </p>}
    {!aliasProblem(sole) && <a href={'#' + path + '?database=' + encodeURIComponent(sole)}
      className="inline-flex min-h-11 items-center mr-4 underline">Open {sole}</a>}
    <button type="button" className="min-h-11 underline" onClick={() => retry?.()}>
      Retry database inventory
    </button>
  </section>
}
