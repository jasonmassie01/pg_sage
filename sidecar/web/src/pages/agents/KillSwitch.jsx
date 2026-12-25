// A kill is an admin-only narrowing action. Scope, phrase and reason are
// checked again at submission, including changes to the available targets.
import { useState } from 'react'
import { Dialog } from '../../components/Dialog'
import { KILL_PHRASE, killAgents, killBody, killReady } from './agentsApi'
import { ContainmentReport } from './ContainmentReport'
import { Button, ErrorBox, TextInput, inputStyle, muted } from './ui'

const SCOPE_TEXT = {
  all: ['every agent', 'Kill all agents'],
  principal: ['one agent', 'Kill this agent'],
  database: ['one database', 'Kill agents on this database'],
}

function Picker({ testId, label, value, onChange, options }) {
  return (
    <label className="text-sm min-w-0" style={muted}>
      {label}{' '}
      <select data-testid={testId} value={value} onChange={e => onChange(e.target.value)}
        className="min-h-10 max-w-full px-2 py-1 rounded text-sm" style={inputStyle}>
        {options.map(([v, text]) => <option key={v} value={v}>{text}</option>)}
      </select>
    </label>
  )
}

function ScopePicker({ form, set, agents, databases }) {
  const live = (agents || []).filter(a => a.status !== 'retired')
  return (
    <div className="flex flex-wrap gap-2 mb-2">
      <Picker testId="agents-kill-scope" label="Scope" value={form.scope}
        onChange={v => set({ scope: v, target: '' })}
        options={Object.entries(SCOPE_TEXT).map(([v, [text]]) => [v, text])
          .filter(([v]) => v === form.scope || v === 'all' ||
            (v === 'principal' ? live.length : databases.length))} />
      {form.scope === 'principal' && (
        <Picker testId="agents-kill-agent" label="Agent" value={form.target}
          onChange={v => set({ target: v })}
          options={[['', 'choose an agent'], ...live.map(a => [a.id, a.name])]} />
      )}
      {form.scope === 'database' && (
        <Picker testId="agents-kill-database" label="Database" value={form.target}
          onChange={v => set({ target: v })}
          options={[['', 'choose a database'], ...databases.map(d => [d, d])]} />
      )}
    </div>
  )
}

function Explanation({ scope, uncertain, partial }) {
  return <div className="text-sm space-y-2" style={{ color: 'var(--text-primary)' }}>
    {uncertain && <p style={{ color: 'var(--yellow)' }}>
      Freeze status unknown. An emergency attempt may still reach the databases.
    </p>}
    <p>{scope === 'database'
      ? 'Try to end agent sessions on this database and freeze access there. Tokens stay valid.'
      : 'Try to freeze the selected agents, block logins, end sessions and revoke their tokens.'}
      {' '}Check the report for any failures. Release normally requires two admins.</p>
    {partial && <p style={muted}>Only loaded agents appear in the picker. Every agent
      includes agents on later pages.</p>}
    <p>Type <strong>{KILL_PHRASE}</strong> to confirm.</p>
  </div>
}

function ready(form, agents, databases) {
  if (!killReady(form.phrase, form.reason, form.scope, form.target)) return false
  if (form.scope === 'principal') {
    return agents.some(a => a.id === form.target && a.status !== 'retired')
  }
  return form.scope === 'all' || databases.includes(form.target)
}

function killError(err) {
  if (err?.status === 503 && err.reason === 'unavailable') {
    return new Error('Kill unavailable. Check for no control database or no monitored database.')
  }
  if (err?.status === 403) return new Error('Administrator access required.')
  if (err?.status === 500 && err.message === 'internal error') return new Error(err.message)
  return new Error('Agent kill unconfirmed.')
}

function KillDialog({ agents, databases, onCancel, onDone, uncertain, partial }) {
  const [form, setForm] = useState({ scope: 'all', target: '', reason: '', phrase: '' })
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState(null)
  const set = patch => setForm(prev => ({ ...prev, ...patch }))
  const allowed = !busy && ready(form, agents, databases)
  async function confirmKill() {
    if (!allowed) return
    setBusy(true)
    setError(null)
    const request = killBody(form)
    try {
      onDone({ report: await killAgents(request), request, databases })
    } catch (err) {
      setError(killError(err))
    } finally {
      setBusy(false)
    }
  }
  return <Dialog open title="Kill agents" onClose={onCancel} busy={busy}
    testId="agents-kill-dialog" width={560}>
    <fieldset disabled={busy} className="space-y-3 min-w-0 mb-3">
      <ScopePicker form={form} set={set} agents={agents} databases={databases} />
      <Explanation scope={form.scope} uncertain={uncertain} partial={partial} />
      <div className="flex flex-wrap gap-2">
        <TextInput testId="agents-kill-reason" value={form.reason}
          onChange={v => set({ reason: v })} placeholder="Reason" />
        <TextInput testId="agents-kill-phrase" value={form.phrase}
          onChange={v => set({ phrase: v })} placeholder={KILL_PHRASE}
          label="Confirmation phrase" />
      </div>
    </fieldset>
    <ErrorBox testId="agents-kill-error" error={error} />
    {error && <p className="text-sm mb-2">Check freezes and sessions before trying again.
      Cancel to refresh agent status.</p>}
    <div className="flex flex-wrap gap-2">
      <Button testId="agents-kill-confirm" danger onClick={confirmKill} disabled={!allowed}>
        {SCOPE_TEXT[form.scope][1]}
      </Button>
      <Button testId="agents-kill-cancel" onClick={onCancel} disabled={busy}>Cancel</Button>
    </div>
  </Dialog>
}

export function KillSwitch({ agents = [], databases = [], onKilled, control = 'ready', partial }) {
  const [open, setOpen] = useState(false)
  const [receipt, setReceipt] = useState(null)
  const uncertain = control === 'uncertain'
  const available = control === 'ready' || uncertain
  function done(result) {
    setOpen(false)
    setReceipt(result)
    onKilled?.()
  }
  return <div>
    {available && <div className="flex justify-end mb-3">
      <button type="button" data-testid="agents-kill-open"
        className="min-h-10 px-3 rounded text-sm text-white bg-red-700"
        onClick={() => { setReceipt(null); setOpen(true) }}>
        {uncertain ? 'Attempt agent kill' : 'Kill agents'}
      </button>
    </div>}
    {open && available && <KillDialog agents={agents} databases={databases}
      uncertain={uncertain} partial={partial} onCancel={() => setOpen(false)} onDone={done} />}
    {receipt && <ContainmentReport receipt={receipt} />}
  </div>
}
