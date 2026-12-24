import { useEffect, useState } from 'react'
import { useAPI } from '../../hooks/useAPI'
import { PermissionSummary } from '../../pages/autonomy/PermissionControl'
import { SignInReview } from '../../pages/users/SignInRequests'
import { LoadingSpinner } from '../LoadingSpinner'
import { OnboardingPanel } from '../onboarding/OnboardingPanel'
import { AIConnection } from '../AIConnection'
import { OldSettings } from './OldSettings'
import { DatabaseChecks } from './DatabaseChecks'
import { PrioritizedHome } from './HomePriorities'
import { MessageHealth } from './MessageHealth'
import { GuidedSetup } from './GuidedSetup'
import { SetupWizard } from './SetupWizard'
import { pickWizardEntry, readSkipped, stepStatus, wizardFinished } from './wizardState'

// HomeSetup is what the home page (the Inbox) shows for setup (ux-04b).
// With zero runtimes an admin gets setup and any periodic visits. A viewer
// sees who can connect the first one. A new install whose wizard is unfinished
// gets the wizard instead of the checklist; once the wizard finishes it
// stays to point at the first look, and the checklist returns. An existing
// install, a viewer, or an unreadable onboarding state keeps the checklist,
// as does a fleet with a database pg_sage cannot read (the checklist names it).

const FAST_POLL_MS = 5000
const POLL_MS = 60000
const INVENTORY_WAIT_MS = 1000

function onboardingURL(database) {
  if (!database || database === 'all') return '/api/v1/onboarding'
  return `/api/v1/onboarding?database=${encodeURIComponent(database)}`
}

function WaitForAdmin() {
  return (
    <div data-testid="setup-wait-admin" className="rounded-lg p-6 text-sm"
      style={{ background: 'var(--bg-card)', border: '1px solid var(--border)' }}>
      No database is connected yet. An admin connects the first one from this page.
    </div>
  )
}

// useWizardEntry picks the wizard's database and keeps it once shown, so
// the finished wizard stays on screen for this visit.
function useWizardEntry(entries, admin) {
  const picked = admin ? pickWizardEntry(entries, readSkipped) : null
  const [kept, setKept] = useState(null)
  if (picked && picked.database !== kept) setKept(picked.database)
  if (picked) return picked
  if (!admin || kept === null || !Array.isArray(entries)) return null
  return entries.find(e => e.database === kept) ?? null
}

// A singleton fleet replaces the saved scope as soon as inventory arrives. Avoid
// issuing every Inbox read twice, but let the page open if that request stalls.
export function HomeSetup(props) {
  const { fleet } = props
  const pending = Boolean(fleet?.loading && !fleet.data && !fleet.error)
  const [timedOut, setTimedOut] = useState(false)
  useEffect(() => {
    if (!pending) return
    const timer = setTimeout(() => setTimedOut(true), INVENTORY_WAIT_MS)
    return () => clearTimeout(timer)
  }, [pending])
  if (pending && !timedOut) return <LoadingSpinner />
  const canReview = props.user?.role === 'admin' && props.authMode !== 'databricks_app'
  return <PrioritizedHome {...props}>
    {(blockQuiet, routine) => <>
      {canReview && <SignInReview />}
      {canReview && props.explicitSetup && <OldSettings />}
      <HomeContent {...props} blockQuiet={blockQuiet} routine={routine} />
    </>}
  </PrioritizedHome>
}

function OptionalAI({ database }) {
  const [open, setOpen] = useState(false)
  return <div>
    <button type="button" className="text-sm underline min-h-11" aria-expanded={open}
      onClick={() => setOpen(!open)}>Optional AI setup</button>
    {open && <AIConnection canEdit database={database} />}
  </div>
}

function HomeContent({
  database, user, authMode, fleet, onSelectDatabase, renderInbox, children, explicitSetup,
  blockQuiet, routine,
}) {
  const admin = user?.role === 'admin'
  const total = fleet?.data?.summary?.total_databases
  const zero = !fleet?.loading && !fleet?.error && total === 0
  const [revision, bump] = useState(0)
  const [connecting, setConnecting] = useState(false)
  const { data, refetch } = useAPI(onboardingURL(database),
    zero || connecting ? FAST_POLL_MS : POLL_MS)
  const entry = useWizardEntry(data?.databases, admin)
  // Once shown, the wizard stays for this visit: a fleet refetch in flight
  // must not unmount it and lose the step the operator is on.
  const [shown, setShown] = useState(false)
  const wanted = admin && (zero || entry !== null)
  if (wanted && !shown) setShown(true)
  if (zero && !admin) return <WaitForAdmin />
  const chosen = data?.databases?.find(row => row?.database === database) ?? entry
  const guided = admin && data?.setup_supported === true && (zero || (
    chosen && !chosen.error && (explicitSetup || chosen.install_kind === 'new')
  ))
  const showWizard = admin && !guided && (wanted || shown)
  const finished = entry !== null &&
    wizardFinished(stepStatus(entry, readSkipped(entry.database)))
  // A database pg_sage cannot read keeps the checklist, which names it.
  const unreadable = (data?.databases || []).some(e => e?.error)
  function changed() {
    bump(n => n + 1)
    setConnecting(entry === null || stepStatus(entry, []).connect !== 'done')
    refetch()
    fleet?.refetch?.()
  }
  const failed = data?.message_health?.code === 'delivery_failed'
  const delivery = admin && !zero && <MessageHealth state={data?.message_health} />
  const context = <>
    {routine}
    {!zero && !explicitSetup && data?.setup_supported && chosen?.database === database &&
      <PermissionSummary key={revision} database={database} />}
    {!failed && delivery}
  </>
  return (
    <div className="space-y-6">
      {failed && delivery}
      {explicitSetup || !renderInbox ? context : renderInbox(zero, blockQuiet, context)}
      {guided && <GuidedSetup database={zero ? null : chosen.database} user={user}
        always={explicitSetup} onChanged={changed} />}
      {explicitSetup && !guided && !zero && !showWizard && <p>
        Choose a connected database or ask your administrator to finish setup.</p>}
      {showWizard && <SetupWizard entry={entry} user={user}
        onChanged={changed} onFinished={refetch} />}
      {!explicitSetup && !zero && !guided && (!showWizard || finished || unreadable) && (
        <OnboardingPanel database={database} authMode={authMode} user={user}
          onSelectDatabase={onSelectDatabase} />
      )}
      {!zero && <div className="space-y-2">
        <div className="flex flex-wrap gap-4">
          <a className="underline text-sm" href="#/databases">Find a database</a>
          {admin && !explicitSetup && <a className="underline text-sm" href="#/setup">Review setup</a>}
        </div>
        <DatabaseChecks database={showWizard && entry?.database || database} role={user?.role} />
      </div>}
      {(showWizard || (guided && explicitSetup)) && <OptionalAI database={entry?.database || database} />}
      {!explicitSetup && !zero && children}
    </div>
  )
}
