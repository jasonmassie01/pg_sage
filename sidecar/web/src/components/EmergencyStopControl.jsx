import { useEffect, useId, useRef, useState } from 'react'
import { Play, ShieldAlert } from 'lucide-react'
import { formatTime } from '../lib/time'
import { CopyHandoff } from './CopyHandoff'
import { Dialog } from './Dialog'
import { controlScope, postControl } from './emergencyReview'

// Monitoring continues while pg_sage blocks changes. A fleet stop also
// applies to new members and can only be lifted for the entire fleet.

function countOf(n, word = 'database') {
  return n + ' ' + word + (n === 1 ? '' : 's')
}

function StoppedAt({ at }) {
  if (!at || !Number.isFinite(Date.parse(at))) return null
  return <>{' at '}<time dateTime={at}>{formatTime(at)}</time></>
}

function Attribution({ db }) {
  return <> by {db.emergency_stopped_by || 'unknown'}
    <StoppedAt at={db.emergency_stopped_at} /></>
}

function PartialFleetStop({ scope, fleetStop }) {
  const selected = scope.stopped.length ? 'Changes stopped on ' : 'Changes may run on '
  return <>
    {scope.all ? scope.stopped.length + ' of ' + countOf(scope.targets.length) + ' stopped'
      : selected + scope.name}. New databases inherit the stop
    by {fleetStop.fleet_stopped_by || 'unknown'}
    <StoppedAt at={fleetStop.fleet_stopped_at} />
  </>
}

function badgeContent(scope, summaryStopped, fleetStop) {
  if (fleetStop?.fleet_stopped === true) {
    if (scope.partial && scope.targets.length) {
      return <PartialFleetStop scope={scope} fleetStop={fleetStop} />
    }
    return <>Fleet stopped by {fleetStop.fleet_stopped_by || 'unknown'}
      <StoppedAt at={fleetStop.fleet_stopped_at} /></>
  }
  const own = scope.all ? scope.fleetStopped : scope.stopped
  if (own.length === 1) {
    return <>{own[0].name} STOPPED<Attribution db={own[0]} /></>
  }
  if (own.length > 1) {
    return <>EMERGENCY STOP: {own.length} of {countOf(scope.targets.length)} stopped</>
  }
  if (scope.fleetStopped.length > 0) {
    return <>EMERGENCY STOP on {countOf(scope.fleetStopped.length, 'other database')}</>
  }
  return summaryStopped ? <>EMERGENCY STOP ACTIVE</> : null
}

function EmergencyStopBadge({ scope, summaryStopped, fleetStop }) {
  const content = badgeContent(scope, summaryStopped, fleetStop)
  if (!content) return null
  return <span data-testid="emergency-stop-badge" role="status"
    className="flex min-w-0 items-center gap-1.5 px-2.5 py-1 rounded text-xs font-semibold"
    style={{ background: 'var(--red-solid)', color: '#fff' }}>
    <ShieldAlert className="shrink-0" size={14} aria-hidden="true" />
    <span>{content}</span>
  </span>
}

// single: the one database of a small install, or the one selected.
const single = scope => scope.targets.length === 1

function stopTarget(scope) {
  return single(scope) ? scope.targets[0].name : 'all ' + countOf(scope.targets.length)
}

function resumeTarget(scope) {
  if (single(scope) && scope.stopped.length) return scope.targets[0].name
  return scope.stopped.length ? countOf(scope.stopped.length, 'stopped database')
    : 'future databases'
}

function MemberList({ members, release = false, label = 'Affected databases' }) {
  return <ul aria-label={label} tabIndex={members.length > 1 ? 0 : undefined}
    className="space-y-1 max-h-[23dvh] overflow-auto">
    {members.map(db => <li key={db.name}>
      <bdi>{db.name}</bdi>{release && <> stopped<Attribution db={db} /></>}
    </li>)}
  </ul>
}

function Consequences({ scope, action, selectedTag, inventoryError }) {
  if (action === 'resume') {
    if (!scope.stopped.length) return <>
      <p>Clear the fleet stop on databases added later. Existing databases already follow
        their own execution policies.</p>
      <MemberList members={scope.targets} label="Current databases" />
    </>
    return <>
      <p>Releasing the stop restores the configured execution policy. Eligible changes can run.</p>
      {scope.review.fleet_stopped_at && !single(scope) &&
        <p>This clears the fleet stop and individual stops across the fleet.</p>}
      <MemberList members={scope.stopped} release />
    </>
  }
  return <>
    <p>PostgreSQL stays online and monitoring continues. pg_sage blocks new changes and
      tries to cancel running actions. Check their results before you resume.</p>
    {inventoryError && <p>The database list could not be refreshed. Verify this target.</p>}
    {scope.all && !single(scope) && <>
      <p>This covers the entire fleet, including databases added later.
        {selectedTag && <> It also affects databases outside the <bdi>{selectedTag}</bdi> tag.</>}
        {' '}Choose All Databases to resume.</p>
      <MemberList members={scope.targets} />
    </>}
    {single(scope) && <p>Use Resume changes in this header when it is safe to continue.</p>}
  </>
}

function ConfirmPanel({ action, scope, busy, onConfirm, onCancel, ...details }) {
  const bodyId = useId()
  const id = 'header-emergency-' + action
  const title = action === 'stop'
    ? 'Stop pg_sage changes on ' + stopTarget(scope) + '?'
    : 'Resume pg_sage changes on ' + resumeTarget(scope) + '?'
  return <Dialog open role="alertdialog" describedBy={bodyId} testId={id + '-dialog'}
    title={<span style={{ overflowWrap: 'anywhere' }}>{title}</span>}
    onClose={onCancel} busy={busy}>
    <div id={bodyId} className="text-sm space-y-2" style={{ overflowWrap: 'anywhere' }}>
      <Consequences scope={scope} action={action} {...details} />
    </div>
    <div className="flex flex-wrap justify-end gap-2 text-sm">
      <button type="button" onClick={onCancel} data-autofocus disabled={busy}
        data-testid={id + '-cancel'} className="px-3 min-h-10 rounded border"
        style={{ borderColor: 'var(--border)' }}>Cancel</button>
      <button type="button" onClick={onConfirm} disabled={busy}
        data-testid={id + '-confirm'} className="px-3 min-h-10 rounded font-semibold"
        style={{ background: 'var(--red-solid)', color: '#fff' }}>
        {!busy ? 'Confirm ' + action : action === 'stop' ? 'Stopping…' : 'Resuming…'}
      </button>
    </div>
  </Dialog>
}

function ControlButton({ action, target, armed, busy, onClick, trigger }) {
  const stop = action === 'stop'
  const label = (stop ? 'Stop' : 'Resume') + ' changes on ' + target
  const tone = stop ? 'var(--red, #e53e3e)' : 'var(--green, #38a169)'
  const Icon = stop ? ShieldAlert : Play
  // Some touch browsers do not focus buttons on activation. Name the
  // opener explicitly so closing this dialog always restores the control.
  const activate = event => {
    event.currentTarget.focus()
    onClick()
  }
  return <button type="button" ref={trigger} onClick={activate} disabled={busy}
    data-testid={'header-emergency-' + action}
    aria-label={stop ? 'Emergency stop changes on ' + target : label}
    aria-haspopup="dialog" aria-expanded={armed === action}
    className="flex min-w-0 items-center gap-1.5 px-2.5 py-1 rounded text-xs
      font-semibold min-h-10 md:min-h-8"
    style={{ color: tone, border: '1px solid ' + tone, background: 'transparent' }}>
    <Icon size={14} className="shrink-0" aria-hidden="true" />
    <span>{label}</span>
  </button>
}

function ChooseScope({ onSelectDB }) {
  return onSelectDB && <button type="button" className="text-xs underline min-h-9"
    onClick={() => onSelectDB('all')}>Choose All Databases</button>
}

function ResumeHelp({ scope, fleetStop, selectedTag, onSelectDB }) {
  if (scope.review || (!scope.stopped.length && !fleetStop?.fleet_stopped)) return null
  if (scope.limited && fleetStop.fleet_stopped) {
    return <span className="text-xs">
      All changes are stopped. Ask an admin to resume them.</span>
  }
  const needAll = selectedTag || (!scope.all && fleetStop?.fleet_stopped)
  return <>
    <span className="text-xs">{needAll ? 'Select All Databases to review a fleet resume.'
      : 'Refresh the database list before you resume.'}</span>
    {needAll && <ChooseScope onSelectDB={onSelectDB} />}
  </>
}

function Controls({ request, scope, fleetStop, selectedTag, inventoryError, onSelectDB }) {
  const [armed, setArmed] = useState(null)
  const arm = action => {
    request.clear()
    setArmed(action)
  }
  const close = () => setArmed(null)
  return <>
    <ControlButton action="stop" target={stopTarget(scope)} armed={armed} busy={request.busy}
      trigger={request.stopButton} onClick={() => arm('stop')} />
    {scope.review && <ControlButton action="resume" target={resumeTarget(scope)}
      armed={armed} busy={request.busy} onClick={() => arm('resume')} />}
    <ResumeHelp scope={scope} fleetStop={fleetStop} selectedTag={selectedTag}
      onSelectDB={onSelectDB} />
    {armed && <ConfirmPanel action={armed} scope={scope} busy={request.busy}
      onCancel={close} onConfirm={() => request.run(armed, close)}
      selectedTag={selectedTag} inventoryError={inventoryError} />}
  </>
}

function StopByHand({ sql }) {
  return <>
    <pre className="overflow-x-auto"><code>{sql}</code></pre>
    <CopyHandoff text={sql} label="Copy" />
    <p>Run it in each database. pg_sage then starts nothing new, and ends a running change
      after about 10 seconds.</p>
  </>
}

function RequestFeedback({ feedback, clear, retry, busy }) {
  if (!feedback) return null
  return <div className="text-xs space-y-1">
    {feedback.message && <p role="status">{feedback.message}</p>}
    {feedback.error && <p role="alert" style={{ color: 'var(--red)' }}>{feedback.error}</p>}
    {feedback.guidance && <p>{feedback.guidance}</p>}
    {feedback.link && <a className="underline" href={feedback.link}>Look at it</a>}
    {feedback.sql && <StopByHand sql={feedback.sql} />}
    {feedback.retry && <button type="button" className="underline py-1 mr-3" disabled={busy}
      onClick={retry}>Try again</button>}
    <button type="button" className="underline py-1" onClick={clear}>Dismiss</button>
  </div>
}

async function refreshAfterChange(refresh) {
  if (!refresh) return
  let timer
  const timeout = new Promise((_, reject) => {
    timer = setTimeout(() => reject(new Error('Refresh timed out')), 30_000)
  })
  try {
    await Promise.race([refresh(), timeout])
  } finally {
    clearTimeout(timer)
  }
}

// Confirmation expires on a changed stop. The response remains visible
// through a poll that confirms the stop, including failed cancellations.
function RequestControl({ scope, onChanged, ...rest }) {
  const active = useRef(false)
  const stopButton = useRef(null)
  const [busy, setBusy] = useState(false)
  const [feedback, setFeedback] = useState(null)
  // A successful poll can replace the opener or remove Resume altogether.
  // Restore keyboard focus only in this same session and only if lost.
  useEffect(() => {
    if (feedback && !busy && document.activeElement === document.body) stopButton.current?.focus()
  }, [feedback, busy])
  const clear = () => setFeedback(null)
  const run = async (action, close) => {
    if (active.current) return
    active.current = true
    setBusy(true)
    const result = await postControl(scope, action)
    try {
      await refreshAfterChange(onChanged)
      setFeedback(result)
    } catch (error) {
      const note = error?.name === 'AbortError' ? 'interrupted' : 'failed'
      const message = 'Inventory refresh ' + note + '.'
      setFeedback({ ...result, error: result.error || message,
        guidance: result.error ? [result.guidance, message].filter(Boolean).join(' ')
          : result.message })
    } finally {
      active.current = false
      setBusy(false)
      close()
    }
  }
  return <>
    <Controls key={scope.revision} scope={scope} request={{ run, busy, clear, stopButton }}
      {...rest} />
    <RequestFeedback feedback={feedback} clear={clear} busy={busy}
      retry={() => run('stop', () => {})} />
  </>
}

export function EmergencyStopControl(props) {
  const scope = controlScope(props)
  return <div className="flex flex-wrap items-center gap-1.5 min-w-0 max-w-full"
    data-testid="header-emergency-controls" style={{ overflowWrap: 'anywhere' }}>
    <EmergencyStopBadge scope={scope} summaryStopped={props.summaryStopped}
      fleetStop={props.fleetStop} />
    {scope.chooseScope && <ChooseScope onSelectDB={props.onSelectDB} />}
    {scope.chooseOne && <span className="text-xs">{props.fleetStop.fleet_stopped
      ? 'All changes are stopped. Ask an admin to resume them.'
      : 'Choose one database to stop or resume its changes.'}</span>}
    {scope.session && <RequestControl key={scope.session} scope={scope}
      onChanged={props.onChanged} inventoryError={props.inventoryError} fleetStop={props.fleetStop}
      selectedTag={props.selectedTag} onSelectDB={props.onSelectDB} />}
  </div>
}
