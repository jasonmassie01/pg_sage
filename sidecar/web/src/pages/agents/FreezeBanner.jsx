// Open fleet and database freezes. Agent-specific freezes belong to the agent drawer.
import { PendingRelease, ReleaseDecision } from './ReleaseDecision'
import { card, muted, when } from './ui'

const keyOf = f => (f.scope === 'fleet' ? 'fleet' : `database-${f.target}`)

function FreezeRow({ freeze, isAdmin, onChanged, fresh }) {
  const k = keyOf(freeze)
  const scope = freeze.scope === 'fleet' ? 'fleet' : freeze.target
  const current = freeze.scope === 'fleet' ? 'Every agent is frozen (fleet)'
    : `Agents on ${freeze.target} are frozen`
  const what = fresh ? current : 'Last known freeze · ' + scope
  return (
    <li data-testid={`agents-freeze-${k}`} className="text-sm mb-3"
      style={{ color: 'var(--text-primary)' }}>
      <strong>{what}</strong>: {freeze.reason}. Set by {freeze.set_by}, {when(freeze.set_at)}.
      <p style={muted}>
        Release normally needs two admins. Single-operator mode allows one with a reason.
        Individual agent freezes stay in place.
      </p>
      {fresh && <PendingRelease freeze={freeze} k={k} />}
      {isAdmin && <ReleaseDecision freeze={freeze} k={k} fresh={fresh}
        refresh={onChanged} applied={onChanged} />}
    </li>
  )
}

function ReadError({ error, isAdmin }) {
  if (error === 'unavailable') {
    return <p data-testid="agents-freezes-unavailable" role="status"
      className="text-sm rounded-lg p-3 mb-3" style={{ ...card, ...muted }}>
      <strong style={{ color: 'var(--text-primary)' }}>Freeze status unknown.</strong>
      {' '}{!isAdmin && 'Ask an admin to check connections. '}
      Check the sign-in database by default, the meta database in meta mode, or the
      configured <code>agents.control_database</code>. Check that at least one monitored
      database is connected, then refresh.
    </p>
  }
  const message = {
    denied: 'Freeze status is restricted. Check your account and fleet permissions.',
    missing: 'Freeze status unavailable. Ask an admin to check the sidecar version.',
    timeout: 'The freeze check timed out. Refresh to verify before releasing access.',
    unknown: 'Freeze read failed. Status unknown. Refresh before releasing access.',
  }
  return <p data-testid="agents-freezes-error" role="alert" className="text-sm mb-3"
    style={{ color: 'var(--yellow)' }}>{message[error]}</p>
}

export function FreezeBanner({ freezes, isAdmin, onChanged }) {
  const { data, error, fresh } = freezes
  const visible = data && (data.items.length > 0 || data.truncated)
  return <>
    {error && <ReadError error={error} isAdmin={isAdmin} />}
    {visible && <div data-testid="agents-freeze-banner" role="status"
      className="rounded-lg p-4 mb-4"
      style={{ ...card, borderColor: 'var(--red)' }}>
      <ul>
        {data.items.map(f => <FreezeRow key={keyOf(f) + '/' + f.id + '/' + f.set_at}
          freeze={f} isAdmin={isAdmin && !error} fresh={fresh} onChanged={onChanged} />)}
      </ul>
      {data.truncated && (
        <p data-testid="agents-freezes-truncated" className="text-xs" style={muted}>
          More freezes are open than shown (200 at most).
        </p>
      )}
    </div>}
  </>
}
