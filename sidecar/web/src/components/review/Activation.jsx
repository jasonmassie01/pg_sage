import { useEffect, useRef, useState } from 'react'
import { useConfirm } from '../../hooks/useConfirm'
import { apiSend } from '../../lib/api'
import { formatTime } from '../../lib/time'
import { CopyHandoff } from '../CopyHandoff'

const mode = {
  off: 'Reviews off', grade_only: 'Grades only', report: 'Advisory investigations',
  approval: 'Investigations with approval requests',
}
const setup = `review:
  enabled: true
  model_pass: "off"
  deep_review:
    enabled: true
    discovery_enabled: true
    proposals_enabled: false
    clone_experiments: false`

const positive = n => Number.isSafeInteger(n) && n > 0
const instant = s => typeof s === 'string' && Number.isFinite(Date.parse(s))

function validTerms(a) {
  return (a.mode === 'report' || a.mode === 'approval') &&
    ['off', 'on', 'auto'].includes(a.model_pass) &&
    [a.max_steps, a.max_seconds, a.max_tool_calls, a.max_tokens, a.interval_hours]
      .every(positive) &&
    [a.model_possible, a.fleet_triage_possible, a.hash_identifiers,
      a.clone_experiments, a.discovery_enabled].every(v => typeof v === 'boolean')
}

function explanation(a, admin) {
  switch (a.state) {
    case 'disabled':
      return 'Automatic investigations are off. A daily grade alone cannot start one.'
    case 'stopped':
      return 'Work has stopped. Ask an administrator to check the stop control before scheduling.'
    case 'waiting_grade':
      return 'pg_sage needs the first grade before an investigation can be requested.'
    case 'ready':
      return admin && a.can_request === true
        ? 'Schedule a first investigation now or let pg_sage wait for a qualifying event.'
        : 'An administrator can check eligibility for a first investigation.'
    case 'queued':
      return 'pg_sage has a pending request. The scheduler groups related triggers into one review.'
    case 'running':
      return 'pg_sage is already working on a review. No new request needed.'
    case 'reviewed':
      return 'A review is on record. Future reviews follow the active schedule and events.'
    default:
      return 'Scheduling status unavailable. Refresh the review before requesting work.'
  }
}

function Timing({ data: a }) {
  const c = a.coverage
  const hasCoverage = Number.isSafeInteger(c?.hours) && c.hours >= 0 &&
    positive(c.required_hours) && c.required_hours <= c.window_hours && c.hours <= c.window_hours
  return <>
    {a.state === 'queued' && instant(a.not_before) && <p>
      Earliest normal start <strong>{formatTime(a.not_before)}</strong>.
      Priority events can advance it. Fleet limits can delay it.</p>}
    {a.state === 'ready' && hasCoverage && <p>
      History for automatic enrollment · {c.hours} of {c.required_hours} required hours
      in the last {c.window_hours} hours. A request cannot fill missing measurements.</p>}
    {instant(a.calendar_at) && <p>Calendar eligibility · {formatTime(a.calendar_at)}</p>}
    {!a.discovery_enabled && <p>Automatic query discovery is disabled.</p>}
  </>
}

function Setup({ admin }) {
  return <details className="space-y-2">
    <summary className="cursor-pointer underline">How to enable investigations</summary>
    <p>An administrator can merge these fields into the existing review section of
      the sidecar YAML and restart pg_sage. The settings apply to all databases on this
      sidecar. Only eligible databases can run investigations.</p>
    <p>Evaluate on a disposable copy first. The example requests reports only. It disables new
      draft changes and clone experiments. Turning off the model pass can retire existing model
      grants. Fleet triage and other model settings are separate.</p>
    {admin && <>
      <pre className="whitespace-pre-wrap text-xs p-3 bg-black/20">{setup}</pre>
      <CopyHandoff text={setup} label="Copy configuration" />
    </>}
  </details>
}

function Terms({ data: a }) {
  return <div className="space-y-2 text-sm">
    <p>Allow {a.interval_hours} {a.interval_hours === 1 ? 'hour' : 'hours'} for related requests
      to join. Priority events may run sooner. Fleet limits may delay the review.</p>
    <p>{a.mode === 'approval'
      ? 'The review can propose a plan. Changes require separate approval.'
      : 'Only a report is requested. No plan is submitted by this investigation.'}</p>
    <p>{a.model_pass === 'off' ? 'The review model pass is off.'
      : a.model_possible
        ? 'A configured model can receive evidence and incur charges. ' +
          (a.hash_identifiers ? 'Identifiers are hashed.' : 'Identifiers may be sent as written.')
        : 'The model pass is configured but currently unavailable.'}</p>
    {a.clone_experiments && <p>Clone experiments are enabled and may incur charges.</p>}
    {a.fleet_triage_possible && <p>Fleet triage can use a model separately and incur charges.</p>}
    <p>Episode limits · {a.max_tokens.toLocaleString('en-US')} tokens · {a.max_steps} steps
      {' · '}{a.max_tool_calls} tool calls · {a.max_seconds} seconds</p>
  </div>
}

async function queue(database) {
  const path = '/api/v1/databases/' + encodeURIComponent(database) + '/review/first'
  const result = await apiSend('POST', path, {})
  if (result?.state !== 'queued' || typeof result.created !== 'boolean') {
    throw new Error('Review receipt missing. Refresh the schedule before trying again.')
  }
  return result.created ? 'Request queued.' : 'Request already queued.'
}

function Request({ database, data, refresh }) {
  const { askConfirm, dialog } = useConfirm()
  const [status, setStatus] = useState('')
  const [error, setError] = useState('')
  const active = useRef(false)
  useEffect(() => () => { active.current = false }, [])
  async function request() {
    if (active.current) return
    active.current = true
    const ok = await askConfirm({
      database, title: 'Request a first Senior DBA investigation?', action: 'Queue review',
      details: <Terms data={data} />,
      consequence: 'This schedules a review for one database using the active policy.',
    })
    if (!ok || !active.current) {
      active.current = false
      return
    }
    setError('')
    setStatus('Requesting review…')
    try {
      const result = await queue(database)
      if (active.current) setStatus(result)
    } catch (err) {
      if (!active.current) return
      setError(err instanceof Error ? err.message : 'Request failed. Check the schedule.')
      setStatus('')
    } finally {
      if (active.current) refresh()
      active.current = false
    }
  }
  return <>
    <button className="handoff-link" type="button" onClick={request} disabled={!!status}>
      Request first investigation</button>
    {dialog}
    {status && <p role="status">{status}</p>}
    {error && <p role="alert">{error}</p>}
  </>
}

export function Activation({ data: a, database, admin, refresh, stale }) {
  if (!a) return null
  const disabled = (a.mode === 'grade_only' || a.mode === 'off') && a.state === 'disabled'
  const valid = validTerms(a)
  const ready = !stale && valid && a.state === 'ready' && a.can_request === true && admin
  const label = Object.hasOwn(mode, a.mode) ? mode[a.mode] : 'Settings unavailable'
  return <section aria-label="Senior DBA" className="p-4 rounded-lg text-sm space-y-2 break-words"
    style={{ background: 'var(--bg-card)', border: '1px solid var(--border)' }}>
    <h2 className="font-semibold">Senior DBA · {label} · {database}</h2>
    {stale || !disabled && !valid
      ? <p>Refresh to confirm the current settings before requesting work.</p>
      : <p>{explanation(a, admin)}</p>}
    {disabled && <Setup admin={admin} />}
    {!disabled && valid && !stale && <>
      <Timing data={a} />
      {ready && <Request key={JSON.stringify([database, a])} data={a} database={database}
        refresh={refresh} />}
      <details className="space-y-2">
        <summary className="cursor-pointer underline">
          Scheduling, limits and possible costs
        </summary>
        <Terms data={a} />
      </details>
    </>}
  </section>
}
