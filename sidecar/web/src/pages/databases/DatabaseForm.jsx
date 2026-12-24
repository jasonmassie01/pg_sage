import { useId, useState } from 'react'
import { ComputeCost } from '../../components/setup/ComputeCost'
import { AutonomyChoice } from './AutonomyChoice'
import { AliasRepair } from './ReservedAlias'
import { reviewedTarget } from './fleetList'
import { aliasProblem } from './databaseAlias'

const SSL_MODES = [
  'disable', 'allow', 'prefer', 'require',
  'verify-ca', 'verify-full',
]
const TRUST_LEVELS = ['observation', 'advisory', 'autonomous']
const EXEC_MODES = ['auto', 'approval', 'manual']
const NUMERIC_FIELDS = new Set(['port', 'max_connections'])

// requestBody sends the write-only action identity (security-09b) only
// when the operator touched it: a changed role (an empty one removes it)
// or a new password, which always travels with its role.
function requestBody(form, storedActionUser) {
  const {
    action_username: actionUser, action_password: actionPassword, ...rest
  } = form
  const body = { ...rest }
  if (actionUser !== storedActionUser || actionPassword) {
    body.action_username = actionUser
  }
  if (actionPassword) body.action_password = actionPassword
  return body
}

function changedDestination(db, form) {
  if (form.host !== db.host || form.port !== (db.port || 5432)) return 'server'
  if (form.database_name !== (db.database_name || '')) return 'database'
  if (form.sslmode !== (db.sslmode || 'require')) return 'SSL mode'
  return ''
}

function changedCredentials(db, form) {
  if (!db) return ''
  const moved = changedDestination(db, form)
  const actionUser = db.action_identity?.username || ''
  const user = db.username || ''
  const reader = (moved || form.username !== user) && !form.password
  const actor = form.action_username && !form.action_password &&
    (moved || form.action_username !== actionUser)
  if (!reader && !actor) return ''
  const password = reader && actor ? 'both passwords' : actor ? 'the action password' : 'the password'
  return 'The ' + (moved || 'user') + ' changed. Enter ' + password + ' again.'
}

function editField(form, field, value, editing) {
  const next = { ...form, [field]: NUMERIC_FIELDS.has(field) ? Number(value) : value }
  if (editing && ['host', 'port', 'database_name', 'sslmode'].includes(field)) {
    next.password = ''
    next.action_password = ''
  }
  if (editing && field === 'username') next.password = ''
  if (editing && field === 'action_username') next.action_password = ''
  return next
}

function failureMessage(data, fallback) {
  return [data?.text || data?.error || fallback, data?.todo].filter(Boolean).join(' ')
}

// Consume the receipt before the form disappears. Never turn an unrelated
// successful response into a completed setup or an edit of a different row.
async function checkSaveReceipt(res, body, previous) {
  const uncertain = 'Save unconfirmed. Check Fleet before trying again.'
  let saved
  try {
    saved = await res.json()
  } catch (error) {
    if (error instanceof SyntaxError || error instanceof TypeError ||
      error.name === 'AbortError') throw new Error(uncertain)
    throw error
  }
  if (!Number.isSafeInteger(saved?.id) || saved.id <= 0 ||
    (previous && saved.id !== previous.id) || saved.name !== body.name) {
    throw new Error(uncertain)
  }
  // Some older replies only have an ID and alias. When the target is
  // returned, require the entire endpoint to match the submitted one.
  const fields = ['host', 'port', 'database_name']
  if (fields.some(field => field in saved) &&
    !fields.every(field => saved[field] === body[field])) {
    throw new Error(uncertain)
  }
}

// initial prefills a new database's fields (the setup wizard's pasted
// URL, ux-04b); onSaved, when given, runs after a save instead of onClose.
export function DatabaseForm(props) {
  if (props.db?.alias_error) {
    return <AliasRepair key={props.db.id + ':' + props.db.updated_at} {...props} />
  }
  return <ConnectionForm key={props.db?.id ?? 'new'} {...props} />
}

function ConnectionForm({
  db, initial, onClose, onSaved, onError, showHeading = true, guided, provider,
}) {
  const isEdit = !!db
  const storedActionUser = db?.action_identity?.username || ''
  const [form, setForm] = useState({
    name: db?.name || '',
    host: db?.host || '',
    port: db?.port || 5432,
    database_name: db?.database_name || '',
    username: db?.username || '',
    password: '',
    sslmode: db?.sslmode || 'require',
    max_connections: db?.max_connections || 2,
    trust_level: db?.trust_level || 'observation',
    execution_mode: db?.execution_mode || 'manual',
    action_username: storedActionUser,
    action_password: '',
    // Round-trip tags: the PUT replaces them, so omitting them wiped
    // tags set through the API or MCP (G9-B10).
    ...(db?.tags ? { tags: db.tags } : {}),
    ...(isEdit ? {} : initial),
  })
  const [saving, setSaving] = useState(false)
  const [testResult, setTestResult] = useState(null)
  const [testing, setTesting] = useState(false)

  function set(field) {
    return e => {
      const value = e.target.value
      setForm(f => editField(f, field, value, isEdit || Boolean(initial?.host)))
    }
  }

  const credentials = changedCredentials(db, form)
  async function handleTest() {
    if (credentials || saving || testing) return
    setTesting(true)
    setTestResult(null)
    try {
      const target = db?.id ? `/api/v1/databases/managed/${db.id}/test`
        : '/api/v1/databases/managed/test-connection'
      const res = await fetch(target, {
        method: 'POST',
        credentials: 'include',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(requestBody(form, storedActionUser)),
        signal: AbortSignal.timeout(10000),
      })
      const data = await res.json()
      const passed = res.ok && data?.status === 'ok' &&
        (!data.action_identity || data.action_identity.status === 'ok')
      setTestResult({ form, data: passed ? data
        : { status: 'error', error: failureMessage(data?.action_identity || data,
          'Could not connect. Check the address.') } })
      return passed
    } catch (err) {
      setTestResult({ form, data: { status: 'error', error: err.name === 'TimeoutError'
        ? 'The server took more than 10 seconds to answer.' : err.message } })
    } finally {
      setTesting(false)
    }
  }

  const invalidAlias = form.name ? aliasProblem(form.name) : ''
  async function handleSubmit(e) {
    e.preventDefault()
    if (invalidAlias || credentials || saving || testing) return
    if (guided && !await handleTest()) return
    setSaving(true)
    try {
      const url = isEdit
        ? `/api/v1/databases/managed/${db.id}`
        : '/api/v1/databases/managed'
      const method = isEdit ? 'PUT' : 'POST'
      const body = requestBody(form, storedActionUser)
      if (isEdit) body.was = reviewedTarget(db)
      const res = await fetch(url, {
        method,
        headers: { 'Content-Type': 'application/json' },
        credentials: 'include',
        body: JSON.stringify(body),
      })
      if (!res.ok) {
        const data = await res.json()
        throw new Error(failureMessage(data, 'Failed to save'))
      }
      await checkSaveReceipt(res, body, db)
      if (onSaved) onSaved()
      else onClose()
    } catch (err) {
      onError(err.message)
    } finally {
      setSaving(false)
    }
  }

  const inputStyle = {
    background: 'var(--bg-main)',
    border: '1px solid var(--border)',
    color: 'var(--text-primary)',
  }

  return (
    <div className="rounded-lg p-4 mb-4"
      style={{
        background: 'var(--bg-card)',
        border: '1px solid var(--border)',
      }}>
      {showHeading && <h2 className="text-sm font-semibold mb-3"
        style={{ color: 'var(--text-primary)' }}>
        {isEdit ? `Edit ${db.name}` : 'Add Database'}
      </h2>}
      <form onSubmit={handleSubmit} data-testid="db-form">
        <ComputeCost host={form.host} provider={provider} />
        <fieldset disabled={testing || saving}>
        <div className="grid sm:grid-cols-3 gap-3 mb-3">
          <Field label="Name" value={form.name}
            onChange={set('name')} style={inputStyle} required
            data-testid="db-name" />
          <Field label="Host" value={form.host}
            onChange={set('host')} style={inputStyle} required
            data-testid="db-host" />
          <Field label="Port" type="number" value={form.port}
            onChange={set('port')} style={inputStyle} required
            data-testid="db-port" />
          <Field label="Database" value={form.database_name}
            onChange={set('database_name')} style={inputStyle}
            required data-testid="db-database" />
          <Field label="Username" value={form.username}
            onChange={set('username')} style={inputStyle} required
            data-testid="db-username" />
          <Field label="Password" type="password"
            value={form.password} onChange={set('password')}
            style={inputStyle}
            placeholder={isEdit ? '(unchanged)' : ''}
            required={!isEdit} data-testid="db-password" />
          <SelectField label="SSL Mode" value={form.sslmode}
            onChange={set('sslmode')} options={SSL_MODES}
            style={inputStyle} data-testid="db-sslmode" />
          <Field label="Max Connections" type="number"
            value={form.max_connections}
            onChange={set('max_connections')} style={inputStyle}
            required data-testid="db-max-connections" />
          {!guided && <AutonomyChoice trustLevel={form.trust_level}
            executionMode={form.execution_mode} disabled={isEdit}
            onChoose={c => setForm(f => ({
              ...f, trust_level: c.trust_level, execution_mode: c.execution_mode,
            }))}>
            <SelectField label="Trust Level" value={form.trust_level}
              onChange={set('trust_level')} options={TRUST_LEVELS}
              style={inputStyle} data-testid="db-trust-level"
              disabled={isEdit} />
            <SelectField label="Execution Mode"
              value={form.execution_mode}
              onChange={set('execution_mode')} options={EXEC_MODES}
              style={inputStyle} data-testid="db-execution-mode"
              disabled={isEdit} />
          </AutonomyChoice>}
        </div>
		{isEdit && (
		  <p className="text-xs mb-3" style={{ color: 'var(--text-secondary)' }}>
		    Change policy in Settings; connection edits preserve the current
		    autonomy and execution policy.
		  </p>
		)}
        {!guided && <ActionIdentityFields form={form} set={set} isEdit={isEdit}
          configured={!!storedActionUser} style={inputStyle} />}

        {testResult?.form === form && (
          <TestResultBanner result={testResult.data} />
        )}

        {credentials && <p role="alert" className="text-sm fleet-error">{credentials}</p>}
        {invalidAlias && <p role="alert" className="text-sm fleet-error">{invalidAlias}</p>}
        <div className="flex flex-wrap gap-2 mt-3">
          <button type="submit" disabled={saving || testing || Boolean(invalidAlias || credentials)}
            data-testid="db-save-button"
            className="px-4 py-1.5 rounded text-sm font-medium"
            style={{ background: 'var(--accent-solid)', color: '#fff' }}>
            {saving ? 'Saving...' : guided ? (testing ? 'Connecting…' : 'Connect') : 'Save'}
          </button>
          {!guided && <button type="button" onClick={handleTest}
            disabled={testing || saving || Boolean(credentials)}
            data-testid="db-test-connection"
            className="px-4 py-1.5 rounded text-sm font-medium"
            style={{
              background: 'var(--bg-main)',
              color: 'var(--text-primary)',
              border: '1px solid var(--border)',
            }}>
            {testing ? 'Testing...' : 'Test Connection'}
          </button>}
          <button type="button" onClick={onClose}
            data-testid="db-cancel-button"
            className="px-4 py-1.5 rounded text-sm"
            style={{ color: 'var(--text-secondary)' }}>
            Cancel
          </button>
        </div>
        </fieldset>
      </form>
    </div>
  )
}

function ActionIdentityFields({ form, set, isEdit, configured, style }) {
  return (
    <fieldset className="mb-3" data-testid="db-action-identity">
      <legend className="text-xs font-semibold mb-1"
        style={{ color: 'var(--text-primary)' }}>
        Action identity (optional)
      </legend>
      <p className="text-xs mb-2" style={{ color: 'var(--text-secondary)' }}>
        A second role on the same database that runs approved changes and
        backend cancel/terminate; the role above then only observes. Clear
        the role to remove it.
      </p>
      <div className="grid sm:grid-cols-3 gap-3">
        <Field label="Action role" value={form.action_username}
          onChange={set('action_username')} style={style}
          data-testid="db-action-username" />
        <Field label="Action password" type="password"
          value={form.action_password} onChange={set('action_password')}
          style={style}
          placeholder={isEdit && configured ? '(unchanged)' : ''}
          data-testid="db-action-password" />
      </div>
    </fieldset>
  )
}

function Field({
  label, type = 'text', value, onChange, style,
  required, placeholder, 'data-testid': testId,
}) {
  const id = useId()
  return (
    <div>
      <label htmlFor={id} className="block text-xs mb-1"
        style={{ color: 'var(--text-secondary)' }}>{label}</label>
      <input id={id} type={type} value={value} onChange={onChange}
        required={required} placeholder={placeholder}
        data-testid={testId}
        className="w-full px-3 py-1.5 rounded text-sm"
        style={style} />
    </div>
  )
}

function SelectField({
	label, value, onChange, options, style, disabled,
	'data-testid': testId,
}) {
  const id = useId()
  return (
    <div>
      <label htmlFor={id} className="block text-xs mb-1"
        style={{ color: 'var(--text-secondary)' }}>{label}</label>
	  <select id={id} value={value} onChange={onChange} disabled={disabled}
        data-testid={testId}
        className="w-full px-3 py-1.5 rounded text-sm"
        style={style}>
        {options.map(o => (
          <option key={o} value={o}>{o}</option>
        ))}
      </select>
    </div>
  )
}

function TestResultBanner({ result }) {
  const isOk = result.status === 'ok'
  return (
    <div role={isOk ? 'status' : 'alert'} className="text-xs p-2 rounded"
      style={{
        background: isOk
          ? 'rgba(16,185,129,0.1)' : 'rgba(239,68,68,0.1)',
        color: isOk ? '#10b981' : '#ef4444',
        border: `1px solid ${isOk
          ? 'rgba(16,185,129,0.3)' : 'rgba(239,68,68,0.3)'}`,
      }}>
      {isOk
        ? `Connected - ${result.pg_version || 'OK'}`
          + (result.extensions?.length
            ? ` | Extensions: ${result.extensions.join(', ')}`
            : '')
        : `Error: ${result.error}`}
    </div>
  )
}
