import { memo, useState } from 'react'
import { WhyNotPanel } from '../../components/WhyNotPanel'
import { RuntimeCells } from './RuntimeCells'
import { registrationID } from './observeInventory'

const TRUST = {
  observation: 'fleet-observe', advisory: 'fleet-warning', autonomous: 'fleet-good',
}
const MODE = { auto: 'fleet-good', approval: 'fleet-warning' }

function Badge({ text, tone = 'fleet-secondary' }) {
  return <span className={`fleet-badge px-2 py-0.5 rounded text-xs ${tone}`}>{text}</span>
}

function RowActions({ db, testing, onTest, onEdit, onDelete, whyNot, setWhyNot }) {
  return (
    <td className="fleet-commands">
      <div className="fleet-actions flex gap-2 justify-end text-xs">
        <button type="button" aria-expanded={whyNot} onClick={() => setWhyNot(open => !open)}
          className="fleet-link">
          Why not?
        </button>
        <button onClick={() => onTest([db])} disabled={testing}
          data-testid="db-test-button" className="fleet-link">
          {testing ? 'Testing...' : 'Test'}
        </button>
        <a href={`#/notifications?mute=${encodeURIComponent(db.name)}`}
          data-testid="db-mute-link" title="Mute this database's notifications"
          className="fleet-secondary">
          Mute
        </a>
        <button onClick={() => onEdit(db)} data-testid="db-edit-button" className="fleet-secondary">
          Edit
        </button>
        <button onClick={() => onDelete(db)} data-testid="db-delete-button" className="fleet-error">
          Delete
        </button>
      </div>
    </td>
  )
}

// Selecting every row changes 500 inputs, but does not change their other 13
// cells. Compare all the data and handlers so a refresh still updates each one.
const RegistrationCells = memo(function RegistrationCells({
  db, runtime, runtimeKnown, onSelectDatabase, result, ...actions
}) {
  return <>
    <td className="fleet-name">
      {db.name}
      {db.tier === 'observe_only' && registrationID(db.id_text) && Number(db.id_text) === db.id &&
        <a className="fleet-link block text-xs underline"
          href={'#/manage-databases?tab=discovered&registration_id=' + db.id_text}>
          View visits<span className="sr-only"> for {db.name}</span></a>}
    </td>
    <td className="fleet-host fleet-secondary">
      {`${db.host ?? ''}:${db.port ?? ''}/${db.database_name ?? ''}`}
    </td>
    <td className="fleet-trust">
      <Badge text={db.trust_level} tone={TRUST[db.trust_level]} />
    </td>
    <td className="fleet-mode">
      <Badge text={db.execution_mode} tone={MODE[db.execution_mode]} />
    </td>
    <td className="fleet-result" data-testid="db-registration">
      {result && (result.status === 'ok'
        ? <Badge text="test: connected" tone="fleet-good" />
        : <Badge text="test: error" tone="fleet-error" />)}
      {!result && !db.enabled && <Badge text="disabled" />}
    </td>
    <RuntimeCells registration={db} runtime={runtime} runtimeKnown={runtimeKnown}
      registeredTrust={db.trust_level} onSelectDatabase={onSelectDatabase} />
    <RowActions db={db} {...actions} />
  </>
})

export const DatabaseRow = memo(function DatabaseRow({
  db, checked, onToggle, columns, ...cells
}) {
  const [whyNot, setWhyNot] = useState(false)
  if (db.alias_error) {
    return <tr data-testid="db-row" className="fleet-row">
      <td colSpan={columns} className="px-4 py-2">
        <strong>Registration #{db.id} · {db.name}</strong>
        <p className="fleet-warning text-sm">{db.alias_error}</p>
        <button type="button" className="fleet-link underline py-2"
          onClick={() => cells.onEdit(db)}>Rename registration</button>
      </td>
    </tr>
  }
  return (<>
    <tr data-testid="db-row" className={checked ? 'fleet-row fleet-picked' : 'fleet-row'}>
      <td className="fleet-choice">
        <input type="checkbox" aria-label={`Select ${db.name}`} data-testid="db-select"
          className="fleet-select" checked={checked} onChange={() => onToggle(db.id)} />
      </td>
      <RegistrationCells db={db} whyNot={whyNot} setWhyNot={setWhyNot} {...cells} />
    </tr>
    {whyNot && (
      <tr className="fleet-row">
        <td colSpan={columns} className="px-4 pb-3">
          <div className="fleet-answer">
            <p className="text-sm font-medium">Why not? · {db.name}</p>
            <WhyNotPanel database={db.name} />
          </div>
        </td>
      </tr>
    )}
  </>)
})
