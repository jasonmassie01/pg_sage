import { formatTime } from '../../lib/time'
import { exactTime } from '../../lib/inboxActivity'

const muted = { color: 'var(--text-secondary)' }
const action = {
  review_exposure: 'Review exposed access', review_ttl: 'Decide whether to keep this database',
  restore_access: 'Restore read access', inspect_sweep: 'Check the missed visit',
  verify_identity: 'Verify this registration', await_sweep: 'Await the first visit',
  check_coverage: 'Check incomplete access tests', open_runtime: 'Open the running database',
}

const labels = { adopt: 'Adopt', extend: 'Extend 24h', ignore: 'Ignore' }

export function Stamp({ value }) {
  if (exactTime(value) === null) return 'unknown'
  return <time dateTime={value}>{formatTime(value)}</time>
}

function count(value) {
  return Number.isSafeInteger(value) && value >= 0
    ? value + (value === 1 ? ' exposure issue' : ' exposure issues') : 'unknown'
}

function measurement(m, at) {
  const when = exactTime(m.swept_at)
  const fresh = m.status === 'ok' && !m.overdue && when !== null && when <= exactTime(at)
  const complete = m.limited === false && m.coverage_pct === 100
  if (!fresh || (m.exposure_findings === 0 && !complete)) return 'unknown'
  return count(m.exposure_findings)
}

function Reading({ m, at }) {
  if (!m.enabled || ['full', 'disabled', 'identity_mismatch'].includes(m.status)) return null
  const pct = m.coverage_pct
  const covered = Number.isFinite(pct) && pct >= 0 && pct <= 100
  const previous = count(m.last_known_exposure_findings)
  return <div className="space-y-1">
    <div>
      Current <strong>{measurement(m, at)}</strong>
      {covered && <> · {Number(pct.toFixed(1))}% of access checks complete</>}
      {m.limited && !covered && ' · Checks incomplete'}
    </div>
    {previous !== 'unknown' && <div>Last known · {previous} · <Stamp value={m.last_observed_at} />
    </div>}
    <div className="text-xs" style={muted}>
      Latest visit <Stamp value={m.swept_at} /> {m.overdue && ' · Overdue'}
    </div>
  </div>
}

function Timing({ entity: e }) {
  return <dl className="grid gap-x-4 gap-y-2 grid-cols-2 lg:grid-cols-4 text-xs mt-2">
    {[['Registered', e.registered_at || e.first_seen], ['Enrolled', e.enrolled_at],
      ['First grade', e.first_graded_at], ['Baseline', e.baseline_at]].map(([key, val]) =>
      <div key={key}><dt style={muted}>{key}</dt><dd><Stamp value={val} /></dd></div>)}
  </dl>
}

function Provenance({ member: m, row, id, reg }) {
  const entity = m || row
  return <div className="flex flex-wrap gap-x-3 gap-y-1 text-xs" style={muted}>
    <span>Owner <b>{entity.owner || 'unknown'}</b></span>
    <span>Creator {entity.creator || 'unknown'}</span>
    <span>Source {entity.source || 'unknown'}</span>
    {entity.set_name && <span>Policy {entity.set_name}</span>}
    {reg && <span>Registration {reg}</span>}
    {id && <span>Discovery {id}</span>}
  </div>
}

function Guidance({ item }) {
  const { member: m, conflict, row } = item
  if (m?.status === 'disabled') return <p>Disabled. Verify the registration before enabling it.</p>
  if (conflict) return <p style={{ color: 'var(--yellow)' }}>
    Link unconfirmed. Verify the registration and refresh before acting.
  </p>
  if (!m) return row.status === 'candidate' && !row.already_managed
    ? <p>Confirm ownership before ignoring this database.</p> : null
  const label = Object.hasOwn(action, m.next_action) ? action[m.next_action] : ''
  return <div>
    {label && <h4 className="font-semibold">{label}</h4>}
    {m.reason && m.next_action !== 'none' && <p style={muted}>{m.reason}</p>}
  </div>
}

function Controls({ item, pending, act, locked }) {
  if (locked || !item.actions.length) return null
  return <div className="flex flex-wrap gap-x-4 gap-y-2 items-center">
    <div className="flex flex-wrap gap-2">
      {item.actions.map(key => <button type="button" key={key}
        data-testid={key + '-' + item.id} disabled={pending}
        className="px-3 py-2 rounded-lg text-sm font-medium disabled:opacity-60"
        style={{ background: 'var(--bg-hover)', border: '1px solid var(--border)' }}
        onClick={() => act(item, key)}>{labels[key]}</button>)}
    </div>
    <p className="flex-1 min-w-40 text-xs" style={muted}>{item.reg
      ? 'Extend adds one day. Adopt removes expiry and the discovery limit. Trust stays unchanged.'
      : 'Ignore prevents enrollment of this database.'}</p>
  </div>
}

export function VisitDetails({ item, at, pinned, ...props }) {
  const { member: m, row, reg } = item
  const border = item.weight === 3 ? 'var(--red)' : item.weight > 0
    ? 'var(--yellow)' : 'var(--border)'
  const title = m?.name || row.dbname
  const discovery = m?.discovery_status || row?.status
  const status = m?.status === 'identity_mismatch' ? 'identity mismatch' : m?.status
  const expires = (m || row).expires_at
  return <li className="rounded-lg p-4 space-y-2.5 break-words"
    data-testid={reg ? 'registration-row-' + reg : 'discovery-row-' + item.id}
    style={{ background: 'var(--bg-card)', border: '1px solid var(--border)',
      borderLeft: '3px solid ' + border, overflowWrap: 'anywhere' }}>
    <div className="flex items-center flex-wrap gap-x-3 gap-y-1">
      <h3 className="text-base font-semibold">{title}</h3>
      {m?.dbname && m.dbname !== title && <span>{m.dbname}</span>}
      <span className="text-xs" style={muted}>
        {discovery === 'candidate' ? 'Discovered' : discovery}
      </span>
      {status && <span className="text-xs font-medium">Visit · {status}</span>}
      {!pinned && reg && <a className="underline ml-auto text-xs"
        href={'#/manage-databases?tab=discovered&registration_id=' + reg}>
        Open visit<span className="sr-only"> for {title}</span></a>}
    </div>
    <Provenance {...item} />
    <Guidance item={item} />
    {row?.last_error && <p style={{ color: 'var(--yellow)' }}>
      Discovery failed. Check the source connection.</p>}
    {m && <Reading m={m} at={at} />}
    {expires && <p>{m?.ttl_state === 'expired' ? 'Expired' : 'Expires'} <Stamp value={expires} />
      {m?.ttl_review && ' · Review with owner'}</p>}
    {m?.ttl_review && !expires && <p>Review requested. No expiry is set.</p>}
    <Controls item={item} {...props} />
    {pinned ? <Timing entity={m} /> : <details>
      <summary className="text-xs cursor-pointer" style={muted}>Registration history</summary>
      <Timing entity={m || row} />
    </details>}
  </li>
}
