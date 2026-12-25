import { useRef, useState } from 'react'
import { useAPI } from '../../hooks/useAPI'
import { apiSend } from '../../lib/api'
import { formatTime } from '../../lib/time'
import { cardURL, detailProblem, validDatabase } from './cardBinding'

const button = 'px-3 py-1 rounded border text-sm'
const name = text => typeof text === 'string' && !!text.trim()
const kind = value => name(value) ? value.replaceAll('_', ' ') : 'change'

export function DecisionChoices({ card, busy, onSave }) {
  const query = useAPI(cardURL(card.database, card.queue_id), 0)
  const [confirm, setConfirm] = useState('')
  if (query.loading) return <p role="status">Checking how long this can wait…</p>
  const { answers, card: latest } = query.data || {}
  if (detailProblem(query, card.database, card.queue_id) ||
    latest.card_hash !== card.card_hash || latest.sql !== card.sql ||
    ![1, 168].includes(answers?.not_now_hours)) {
    return <p role="alert">Cannot confirm the choices. Refresh this request before deciding.</p>
  }
  const permanent = answers.never_available === true && name(answers.object) && name(answers.kind)
  const version = JSON.stringify([card.card_hash, answers.kind, answers.object])
  return <div className="space-y-2 text-sm">
    <p>Close this request without running it. You can change your mind in Saved answers.</p>
    <div className="flex flex-wrap gap-2">
      <button type="button" className={button} disabled={busy}
        onClick={() => onSave({ answer: 'not_now' })}>
        {answers.not_now_hours === 1 ? 'Ask in 1 hour' : 'Ask in 7 days'}
      </button>
      {permanent && <button type="button" className={button} disabled={busy}
        onClick={() => setConfirm(version)}>Never for <bdi>{answers.object}</bdi></button>}
    </div>
    {permanent && confirm === version && <div>
      <p>Stop asking about {kind(answers.kind)} on <bdi>{answers.object}</bdi> in{' '}
        <bdi>{card.database}</bdi>. Other changes can still come up for review.</p>
      <button type="button" className={button} disabled={busy}
        onClick={() => onSave({ answer: 'never', object: answers.object })}>
        Save this answer
      </button>
      <button type="button" className={button} disabled={busy}
        onClick={() => setConfirm('')}>Cancel</button>
    </div>}
  </div>
}

function validAnswer(row) {
  const id = typeof row?.id === 'string' ? /^[1-9]\d*$/.test(row.id) :
    Number.isSafeInteger(row?.id) && row.id > 0
  return id && name(row.kind) && (row.object == null || typeof row.object === 'string') &&
    (row.answer === 'never' || (row.answer === 'not_now' &&
      name(row.until) && Number.isFinite(Date.parse(row.until))))
}

function Restore({ row, url, registration, refresh }) {
  const [confirm, setConfirm] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const active = useRef(false)
  const target = row.object || kind(row.kind)
  async function restore() {
    if (active.current) return
    active.current = true
    setBusy(true)
    try {
      const key = encodeURIComponent(registration)
      const data = await apiSend('DELETE', url + '/' + row.id + '?registration_key=' + key)
      if (data?.ok !== true) throw new Error('The server did not confirm this change.')
      await refresh()
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Could not confirm this change.')
    } finally {
      setBusy(false)
    }
  }
  if (error) return <p role="alert">{error} Reopen Saved answers to check.</p>
  return <div className="flex flex-wrap gap-2">
    {confirm ? <>
      <button type="button" className={button} disabled={busy} onClick={restore}>
        Confirm for <bdi>{target}</bdi>
      </button>
      <button type="button" className={button} disabled={busy}
        onClick={() => setConfirm(false)}>Cancel</button>
    </> : <button type="button" className={button} onClick={() => setConfirm(true)}>
      Ask again
    </button>}
  </div>
}

function AnswersList({ database }) {
  const url = '/api/v1/databases/' + encodeURIComponent(database) + '/answers'
  const { data, error, loading, refetch } = useAPI(url, 0)
  if (loading) return <p role="status">Looking up saved answers…</p>
  const { answers: rows, registration_key: registration } = data || {}
  if (error || data?.database !== database || !name(registration) ||
    !Array.isArray(rows) || !rows.every(validAnswer) ||
    new Set(rows.map(row => String(row.id))).size !== rows.length) {
    return <p role="alert">Could not confirm saved answers for {database}.{' '}
      <button type="button" className={button} onClick={() => refetch()}>Try again</button>
    </p>
  }
  if (!rows.length) return <p role="status">No saved answers for {database}.</p>
  return <div className="space-y-2">
    <p>Ask again lets pg_sage suggest a change again for {database}. It runs nothing.</p>
    <ul className="space-y-2">{rows.map(row =>
      <li key={JSON.stringify([registration, row])} className="flex flex-wrap gap-2 items-center">
        <strong>{kind(row.kind)}</strong> <bdi>{row.object}</bdi>
        {row.answer === 'never' ? 'Do not ask' : 'Paused until ' + formatTime(row.until)}
        <Restore row={row} url={url} registration={registration} refresh={refetch} />
      </li>)}</ul>
  </div>
}

export function SavedAnswers({ database }) {
  const [open, setOpen] = useState(false)
  if (!validDatabase(database)) return null
  return <div className="space-y-2 text-sm">
    <button type="button" className={button} aria-expanded={open}
      onClick={() => setOpen(!open)}>Saved answers</button>
    {open && <AnswersList key={database} database={database} />}
  </div>
}
