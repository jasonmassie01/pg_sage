import { useId, useRef, useState } from 'react'
import { ClassFinder } from './ClassFinder'
import './autonomyStart.css'

const noSettings = new Map([
  ['trust ceiling observation', 'Observation is set. You can still investigate issues.'],
  ['execution mode is manual', 'Database changes are manual.'],
  ['executor is disabled', 'The service that runs changes is disabled.'],
  ['no executor policy is attached to this database', 'No execution policy is attached.'],
  ['database is a replica: changes run on the primary',
    'This is a replica. Changes belong on the primary.'],
])

function heading(data, stale) {
  const { counts: c } = data
  const auto = c.acts_then_tells + c.acts_in_window
  if (stale) return 'Last snapshot only'
  if (data.stop) return 'Emergency stop reported'
  if (auto > 0) return auto === 1 ? '1 class may act without approval'
    : `${auto} classes may act without approval`
  if (c.unknown || data.incomplete) return 'Some permissions are unknown'
  if (c.observes === c.all) return 'Watch only'
  return 'No unattended changes'
}

function Answer({ data, stale }) {
  const { counts: c, sharedReason } = data
  const allWatch = c.observes === c.all
  const breakdown = [
    c.observes && (c.observes === 1 ? '1 watches only' : `${c.observes} watch only`),
    c.asks_first && (c.asks_first === 1 ? '1 asks first' : `${c.asks_first} ask first`),
    c.acts_then_tells && (c.acts_then_tells === 1 ? '1 acts and notifies'
      : `${c.acts_then_tells} act and notify`),
    c.acts_in_window && `${c.acts_in_window} in a maintenance window`,
    c.unknown && `${c.unknown} with mode unknown`,
  ].filter(Boolean)
  return <div data-testid="autonomy-answer">
    <p className="text-xs font-semibold" style={{ color: 'var(--text-secondary)' }}>
      {data.scope} · {c.all} {c.all === 1 ? 'class' : 'classes'}
      {data.databases > 1 && ' counted per database'}
    </p>
    <h2 className="text-lg font-semibold">{heading(data, stale)}</h2>
    {!allWatch && <p>{breakdown.join(' · ')}</p>}
    {allWatch && !stale && <p>pg_sage won’t make these changes on its own.{' '}
      {noSettings.get(sharedReason)}</p>}
    {!stale && !allWatch && !data.stop && <p className="text-xs mt-1">
      Policy and safety checks can still hold a change. See Changes for actual work.
    </p>}
  </div>
}

function nextStep(data, enforced) {
  const reason = data.sharedReason
  if (data.stop) return 'Check with the database owner before changing permissions.'
  if (!enforced) return 'Check the current settings with the owner before relying on levels.'
  if (data.incomplete || data.counts.unknown) return 'Check the missing details with the owner.'
  if (data.counts.pending) return 'An admin can review the evidence before deciding.'
  if (data.upgrades) return 'Check the upgrade limits. New outcomes can restore the level.'
  if (data.counts.limited) return 'Check why some classes are below their earned level.'
  if (reason === 'executor is disabled' ||
    reason === 'no executor policy is attached to this database')
    return 'If you expected automation, ask the owner to check the setup.'
  if (data.counts.blockers && !noSettings.has(reason))
    return 'Check the blockers with the database owner if you expected automation.'
  if (data.counts.asks_first) return 'Check Changes to see which actions need a decision.'
  return 'You can leave these settings as they are.'
}

function Handoff({ data, stale, enforced, onWaiting, show }) {
  const n = data.counts.pending
  const label = n === 1 ? '1 promotion awaits an admin' : `${n} promotions await an admin`
  return <div className="autonomy-handoff" data-testid="autonomy-handoff">
    {stale ? <p>Retry the refresh above before relying on permissions or deciding.</p> : <>
      <p className="font-semibold">
        {n > 0 ? label : data.incomplete ? 'Incomplete promotion data' : 'No promotions waiting'}
      </p>
      {n > 0 && <p>Promotions change future permissions.</p>}
      <p>{nextStep(data, enforced)}</p>
      {n > 0 && <div className="flex flex-wrap gap-x-2">
        <button type="button" onClick={() => show('pending')}>Promotion evidence</button>
        <button type="button" onClick={onWaiting}>Go to waiting promotions</button>
      </div>}
    </>}
  </div>
}

export function Enforced({ value }) {
  if (value === true) return null
  return <div data-testid="trust-not-enforced" className="text-sm"
    style={{ color: 'var(--yellow)' }}>
    {value === false ? <>Earned levels are not enforced. Time-based rules apply
      {' '}(<code>sre.autonomy.enforce: false</code>).</> : 'Enforcement is unknown.'}
  </div>
}

function Destinations({ canReview, onHistory }) {
  return <nav className="autonomy-links" aria-label="Inspect work and evidence">
    <a href="#/issues">Issues</a>
    {canReview && <a href="#/changes?tab=pending">Waiting changes</a>}
    <a href="#/ledger">Outcomes</a>
    {onHistory && <button type="button" onClick={onHistory}>History and evidence</button>}
  </nav>
}

export function AutonomyStart({ data, views, stale, enforced, canReview, onWaiting, onHistory,
  children }) {
  const { counts } = data
  const compact = counts.all > 5
  const [open, setOpen] = useState(!compact)
  const [filter, setFilter] = useState('all')
  const [term, setTerm] = useState('')
  const listID = useId()
  const search = useRef(null)
  const list = useRef(null)
  function show(next) {
    setFilter(next)
    setTerm('')
    setOpen(true)
    requestAnimationFrame(() => {
      const region = list.current
      if (!region || region.hidden) return
      const first = next === 'all' ? null : region.querySelector('.autonomy-class > summary')
      const focus = first || region
      focus.focus({ preventScroll: true })
      region.scrollIntoView?.({ block: 'start' })
    })
  }
  if (!counts.all) return children(views, false)
  return <>
    <section className="autonomy-start" data-testid="autonomy-overview">
      <div className="autonomy-answer">
        <Answer data={data} stale={stale} />
        <Enforced value={enforced} />
      </div>
      <Handoff {...{ data, stale, enforced, onWaiting, show }} />
      <div className="autonomy-controls">
        <button type="button" aria-expanded={open} aria-controls={listID}
          onClick={() => open ? setOpen(false) : show('all')}>
          {open ? 'Hide classes' : `Explore ${counts.all} classes`}
        </button>
        <Shortcuts {...{ counts, listID, filter, open, show }} />
      </div>
      <Destinations canReview={canReview} onHistory={onHistory} />
    </section>
    <div ref={list} id={listID} hidden={!open} tabIndex={-1} aria-label="Classes" role="region">
      {open && <ClassFinder {...{ data, views, filter, setFilter, term, setTerm, search }}>
        {visible => children(visible, compact)}
      </ClassFinder>}
    </div>
  </>
}

function Shortcuts({ counts, listID, filter, open, show }) {
  const shortcuts = [
    ['limited', `${counts.limited} limited`],
    ['blockers', `${counts.blockers} blocker${counts.blockers === 1 ? '' : 's'}`],
  ]
  return shortcuts.filter(([key]) => counts[key]).map(([key, label]) => {
    const active = open && key === filter
    return <button key={key} type="button" aria-controls={listID} aria-pressed={active}
      onClick={() => show(active ? 'all' : key)}>{label}</button>
  })
}
