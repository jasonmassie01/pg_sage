import { useEffect, useState } from 'react'
import { useAPI } from '../../hooks/useAPI'
import { apiSend } from '../../lib/api'
import { setTimeZoneMode, useTimeZoneMode } from '../../lib/time'
import { aliasProblem } from '../databases/databaseAlias'
import { BackupAnswer } from '../../components/BackupAnswer'
import { AIConnection } from '../../components/AIConnection'

const base = '/api/v1/settings/plain'
const items = {
  weekly_note: { label: 'Weekly note', choices: ['Monday', 'Friday', 'Off'],
    hint: 'At 9 am in the installation’s time zone. Send even when nothing changed.' },
  change_window: { label: 'When routine changes may run',
    hint: 'For automatic changes that require a window. Try weeknights America/Chicago.' },
  ai_limit: { label: 'Daily AI token limit', type: 'number',
    hint: '50,000 to 50 million shared tokens. Zero removes this cap.' },
  public_url: { label: 'Address of pg_sage', type: 'url',
    hint: 'Include https:// and any path prefix. Without it, messages have no link.' },
}

function suggestedAddress() {
  const { hostname, origin, protocol } = window.location
  if (!['http:', 'https:'].includes(protocol)) return ''
  return /^(localhost|127\..*|\[::1\])$/i.test(hostname) ? '' : origin
}

function Input({ item, value, set, disabled }) {
  const props = { value, disabled, onChange: e => set(e.target.value),
    'aria-label': item.label, className: 'rounded border px-2 py-2 w-full' }
  if (item.choices) return <select {...props}>
    {!item.choices.includes(value) && <option value={value}>Custom · {value}</option>}
    {item.choices.map(c => <option key={c} value={c}>{c}</option>)}
  </select>
  return <input {...props} type={item.type || 'text'} min={0} maxLength={200}
    required={item.type !== 'url'} autoComplete="off" />
}

function useSetting({ field, value, locked, editable, changed, suggest, onDirty }) {
  const item = items[field]
  const initial = suggest && field === 'public_url' && !value ? suggestedAddress() : String(value)
  const [next, setNext] = useState(initial)
  const [was, setWas] = useState(value)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')
  const dirty = String(was) !== next
  useEffect(() => {
    onDirty?.(field, dirty && !locked)
    return () => onDirty?.(field, false)
  }, [field, dirty, locked, onDirty])
  async function save(event) {
    event.preventDefault()
    if (!dirty || busy || locked || !editable) return
    const replacement = item.type === 'number' ? Number(next) : next
    setBusy(true)
    setError('')
    setNotice('')
    try {
      const res = await apiSend('PUT', base + '/' + field + '?database=all',
        { was, value: replacement })
      if (res?.status !== 'updated') throw new Error('Save unconfirmed. Reload before trying again.')
      const saved = field === 'public_url' ? replacement.replace(/\/+$/, '') : replacement
      setWas(saved)
      setNext(String(saved))
      setNotice(res.pending_restart?.length ? 'Saved. Check changes waiting for restart.' : 'Saved.')
      changed?.()
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Could not confirm this save.')
    } finally { setBusy(false) }
  }
  function set(v) {
    setNext(v)
    setNotice('')
    setError('')
  }
  return { save, item, next, busy, dirty, set, notice, error }
}

function Setting({ field, value, locked, editable, changed, suggest, onDirty }) {
  const { save, item, next, busy, dirty, set, notice, error } = useSetting({
    field, value, locked, editable, changed, suggest, onDirty,
  })
  return <form onSubmit={save} className="space-y-1">
    <strong>{item.label}</strong>
    <div className="flex items-center flex-wrap gap-2">
      <div className="grow min-w-0">
        <Input item={item} value={next} disabled={locked || !editable || busy}
          set={set} />
      </div>
      {editable && !locked && <button type="submit" className="underline min-h-11"
        disabled={busy || !dirty} aria-label={'Save ' + item.label}>Save</button>}
    </div>
    <p className="text-xs">{item.hint}</p>
    {locked && <details><summary>Set in the configuration file.</summary><code>{locked}</code>
    </details>}
    {notice && <p role="status">{notice}</p>}
    {error && <p role="alert">{error}</p>}
  </form>
}

export function SharedSettings({ changed, addressOnly, disabled, onDirty }) {
  const q = useAPI(base + '?database=all', 0)
  const { database, values, editable, set_in_file: fixed } = q.data || {}
  if (q.loading) return <p role="status">Reading shared settings…</p>
  if (q.error || database !== 'all' || !values) return <p role="alert">
    Could not read shared settings.{' '}
    <button type="button" className="underline" onClick={() => q.refetch()}>Try again</button>
  </p>
  const fields = addressOnly ? ['public_url'] : Object.keys(items)
  const individual = values.uses_daily_tokens === false
  return <div className="space-y-4 text-sm">
    <p>Each Save applies to every database on this installation.</p>
    {disabled && editable && <p>Save or discard your changes below first.</p>}
    {individual && !addressOnly && <p>The configuration file sets individual AI budgets.</p>}
    {fields.filter(k => !(individual && k === 'ai_limit')).map(field =>
      ['string', 'number'].includes(typeof values[field]) &&
      <Setting key={field + values[field]} field={field} value={values[field]}
        locked={fixed?.[field]} editable={!disabled && editable === true}
        suggest={addressOnly} changed={changed} onDirty={onDirty} />)}
    {!addressOnly && <p>AI may receive table names and query text.
      {values.redact_numbers === true
        ? ' pg_sage removes long numbers in supported comparisons.'
        : ' Check the settings for numeric literals before sharing queries.'}
    </p>}
  </div>
}

function BrowserTime() {
  const zone = useTimeZoneMode()
  return <label>Times shown in this browser{' '}
    <select className="rounded border p-2" value={zone}
      onChange={e => setTimeZoneMode(e.target.value)}>
      <option value="local">Local time</option>
      <option value="utc">UTC</option>
    </select>
  </label>
}

function Options({ title, initial, children }) {
  const [open, setOpen] = useState(initial)
  const [seen, setSeen] = useState(initial)
  return <div>
    <button type="button" className="underline min-h-11 text-left" aria-expanded={open}
      onClick={() => { setSeen(true); setOpen(!open) }}>{title}</button>
    {seen && <div hidden={!open}>{children}</div>}
  </div>
}

export function Everyday({ database, admin, section, onChange, disabled, onDirty }) {
  const named = !aliasProblem(database)
  return <section className="space-y-2 border rounded p-4 text-sm" aria-label="Common settings">
    <h2 className="font-semibold">Common settings</h2>
    <div className="flex items-center flex-wrap gap-x-5 gap-y-2">
      <a className="underline" href={'#/permission' + (named ? '?database=' + encodeURIComponent(database) : '')}>
        What pg_sage may do</a>
      <a className="underline" href="#/messages">Where to reach you</a>
      <a className="underline" href="#/people">Who can sign in</a>
      <BrowserTime />
    </div>
    <p>Ending a stuck session requires a person to review it.</p>
    {named ? <Options title={'Backups and restore reminders for ' + database}
      initial={section === 'backups'}>
      <BackupAnswer database={database} canEdit={admin} />
    </Options> : <p>Choose one database to review its backups and restore reminders.</p>}
    <Options title="Shared settings for all databases" initial={section === 'shared'}>
      <SharedSettings changed={onChange} disabled={disabled} onDirty={onDirty} />
    </Options>
    <Options title="AI provider and model" initial={section === 'ai'}>
      <AIConnection canEdit={admin} database={database} />
    </Options>
  </section>
}
