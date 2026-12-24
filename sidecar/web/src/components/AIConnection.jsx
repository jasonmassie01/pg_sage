import { useRef, useState } from 'react'
import { useAPI } from '../hooks/useAPI'
import { jsonWrite, uncachedGet } from '../lib/api'
import { formatTime } from '../lib/time'

const field = 'rounded border bg-transparent p-2 w-full min-w-0'
const button = 'rounded border px-3 py-2 text-sm font-medium disabled:opacity-50'
const labels = { connected: 'Connected', configured: 'Configured · test to confirm',
  not_connected: 'Not connected', pending_restart: 'Restart pending',
  needs_setup: 'Connection needs attention' }

async function api(path, body) {
  const url = '/api/v1/ai/' + path
  if (path === 'sent') return uncachedGet(url)
  const res = await jsonWrite('POST', url, body, { cache: 'no-store' })
  const data = await res.json()
  if (!res.ok) throw new Error(data?.error || 'Could not confirm the connection. Refresh and check.')
  return data
}

function SendHistory({ history }) {
  if (!history) return null
  return <div className="space-y-2">
    <p>Requests since {formatTime(history.started)}. For privacy, prompts,
      answers and keys are excluded. Up to 50 recent requests are kept in memory.</p>
    {!history.calls.length && <p>No provider responses recorded yet.</p>}
    <ol className="max-h-52 space-y-1 overflow-y-auto">
      {history.calls.map((row, i) => <li key={i}>
        {formatTime(row.at)} · {row.purpose} · {row.bytes} bytes ·
        {' '}{row.messages} messages · {row.tools} tools
      </li>)}
    </ol>
  </div>
}

function ServiceFields({ providers, service, select, form, edit, models }) {
  return <div className="grid gap-3">
    <label>AI service
      <select className={field} value={service.id} onChange={e => select(e.target.value)}>
        {providers.map(p => <option key={p.id} value={p.id}>{p.name}</option>)}
      </select>
    </label>
    {service.endpoint_editable
      ? <label>Service address
        <input className={field} type="url" value={form.endpoint} autoComplete="off"
          onChange={e => edit('endpoint', e.target.value)} />
      </label> : <p className="break-all">{service.endpoint}</p>}
    {service.key !== 'none' && <label>API key
      <input className={field} type="password" autoComplete="new-password" value={form.api_key}
        placeholder={service.key === 'optional' ? 'Optional' : 'Enter a fresh key'}
        onChange={e => edit('api_key', e.target.value)} />
    </label>}
    <label>Model name
      <input className={field} value={form.model} onChange={e => edit('model', e.target.value)}
        autoComplete="off" list="available-ai-models" />
      <datalist id="available-ai-models">
        {models.map(m => <option key={m.id} value={m.id}>{m.name}</option>)}
      </datalist>
    </label>
  </div>
}

function ConnectionForm({ status, providers, run, busy, models, reset }) {
  const initial = providers[0]
  const [form, set] = useState({ provider: initial.id, endpoint: initial.endpoint || '',
    model: '', api_key: '' })
  const [tokens, limit] = useState(String(status.daily_tokens ?? 500000))
  const [changeLimit, replace] = useState(false)
  const service = providers.find(p => p.id === form.provider)
  const edit = (k, v) => set(prev => ({ ...prev, [k]: v }))
  function select(id) {
    const provider = providers.find(p => p.id === id)
    set({ provider: id, endpoint: provider.endpoint || '', model: '', api_key: '' })
    reset()
  }
  function send() {
    const body = { ...form, expected_generation: status.generation }
    if (changeLimit) body.daily_tokens = Number(tokens)
    edit('api_key', '')
    run('connect', body)
  }
  const invalid = changeLimit && (!tokens || !Number.isSafeInteger(Number(tokens))
    || (Number(tokens) !== 0 && (Number(tokens) < 50000 || Number(tokens) > 50000000)))
  return <fieldset disabled={busy} className="space-y-3">
    <ServiceFields {...{ providers, service, form, edit, select, models }} />
    {!status.limit_locked && <label className="block">
      <input type="checkbox" checked={changeLimit} onChange={e => replace(e.target.checked)} />
      {' '}Change the shared daily token limit
    </label>}
    {changeLimit && <label className="block">Tokens per day (0 for unlimited)
      <input className={field} value={tokens} type="number" min="0" max="50000000"
        onChange={e => limit(e.target.value)} />
      <span>Use 50,000 to 50,000,000. The limit resets at midnight UTC.</span>
    </label>}
    <div className="flex flex-wrap gap-2">
      <button type="button" className={button} onClick={() => run('models', form)}>
        List models</button>
      <button type="button" className={button} disabled={!form.model.trim() || invalid}
        onClick={send}>Test and connect</button>
    </div>
  </fieldset>
}

function ActiveModel({ status, run, busy }) {
  const [confirm, ask] = useState(false)
  if (status.state === 'not_connected') return null
  return <div className="flex flex-wrap gap-2">
    <button className={button} type="button" onClick={() => run('test', {})} disabled={busy}>
      Test connection</button>
    {!confirm && <button className={button} type="button" disabled={busy}
      onClick={() => ask(true)}>Disconnect</button>}
    {confirm && <div className="space-y-2">
      <p>Disconnect AI for the whole installation and clear its saved key?
        The built-in checks keep working.</p>
      <button type="button" className={button} disabled={busy}
        onClick={() => run('disconnect', { expected_generation: status.generation })}>
        Disconnect and clear key</button>{' '}
      <button type="button" className={button} disabled={busy}
        onClick={() => ask(false)}>Cancel</button>
    </div>}
  </div>
}

function ConnectionStatus({ row }) {
  return <>
    <p><strong>{labels[row.state] || 'Could not confirm connection'}</strong>
      {row.state !== 'not_connected' && row.model ? ' · ' + row.model : ''}</p>
    {row.shared_limit && <p>Daily token limit · {row.daily_tokens === 0
      ? 'Unlimited' : row.daily_tokens.toLocaleString('en-US')}. Background work can use up to
      60% of a fixed limit. The last 15% is reserved for incidents.</p>}
    {row.can_tools === false && <p role="alert">The model returned text without calling a
      tool. Free-form questions, index and settings ideas and incident notes may be unavailable.
      Choose a model with tool support. The ten built-in questions remain available.</p>}
  </>
}

function useConnection(canEdit) {
  const status = useAPI('/api/v1/ai/status', 0, uncachedGet)
  const row = Object.hasOwn(labels, status.data?.state) ? status.data : null
  const allowed = canEdit && row?.can_edit && !status.error
  const choices = useAPI(allowed ? '/api/v1/ai/providers' : null, 0, uncachedGet)
  const providers = allowed && Array.isArray(choices.data?.providers)
    ? choices.data.providers.filter(p => p && typeof p.id === 'string') : []
  const [models, list] = useState([])
  const [busy, wait] = useState(false)
  const [error, fail] = useState('')
  const [message, say] = useState('')
  const [history, log] = useState(null)
  const lock = useRef(false)
  async function run(op, body) {
    if (lock.current) return
    lock.current = true
    wait(true)
    fail('')
    say('')
    try {
      const result = await api(op, body)
      if (op === 'sent') return log(result)
      if (op === 'models') {
        list(result.models || [])
        return say('Select a model or enter its name.')
      }
      await status.refetch()
      say(op === 'disconnect' ? 'Disconnected.' : 'The service answered the connection test.')
    } catch (err) {
      fail(err.message)
    } finally {
      wait(false)
      lock.current = false
    }
  }
  return { row, providers, models, run, busy,
    error: error || status.error || choices.error, message, history, reset: () => list([]) }
}

export function AIConnection({ canEdit }) {
  const state = useConnection(canEdit)
  const { row, providers, run, busy, history } = state
  return <section className="space-y-3 text-sm" aria-label="AI connection">
    <h3 className="font-semibold text-base">Connect AI (optional)</h3>
    <p>Database checks and ten built-in questions work without a model.</p>
    {row && <ConnectionStatus row={row} />}
    {canEdit && row && <>
      {row.can_edit && providers.length > 0 ? <>
        <ActiveModel status={row} key={'active' + row.generation} run={run} busy={busy} />
        <details open={row.state === 'not_connected'}>
          <summary>{row.state === 'not_connected' ? 'Connection details' : 'Change service'}</summary>
          <p className="my-2">Testing sends a short sample and may cost tokens. After connecting,
            AI can receive your questions, query patterns, timings and schema details.
            Keep sensitive information out of questions.</p>
          <ConnectionForm key={row.generation} status={row} {...state} />
        </details>
      </> : !row.can_edit && <p>Connection settings are read-only here. Configure llm.endpoint,
        llm.model and authentication in your installation settings.</p>}
      <button className={button} type="button" disabled={busy}
        onClick={() => run('sent')}>View recent AI requests</button>
      <SendHistory history={history} />
    </>}
    {busy && <p role="status">Checking the service…</p>}
    {state.error && <p role="alert">{state.error}</p>}
    {state.message && <p role="status">{state.message}</p>}
  </section>
}
