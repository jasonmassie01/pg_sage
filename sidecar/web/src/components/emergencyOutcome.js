import { releaseConnections } from '../lib/connections'

// What a stop or resume did, in words (UI-08). An answer that is lost or is
// no confirmation is never guessed: the stop flags, which the server reads
// from memory, are asked again and the page says what they say.

const RELEASE_MS = 50 // for the other tabs to close their streams
const SEND_MS = 10_000
const CHECK_MS = 4000 // together less than the 15 s the other tabs wait

export const STOP_SQL = "SELECT sage.emergency_stop(true, 'your name');"
const RESUMED = 'Resume recorded. Each database follows its execution policy.'

const map = value => !!value && typeof value === 'object' && !Array.isArray(value)
const wait = ms => new Promise(resolve => setTimeout(resolve, ms))

// unsure is an answer that does not say what is true.
const unsure = (reason = '', saved = true) => ({ unsure: true, reason, saved })

function stoppedText(scope, count = 0) {
  const what = scope.all ? 'All changes are stopped.'
    : 'All changes on ' + scope.name + ' are stopped.'
  if (!count) return what
  return what + (count === 1 ? ' 1 running change was stopped.'
    : ' ' + count + ' running changes were stopped.')
}

function receivedStop(scope, data) {
  const { stopped, cancelled_actions: cancelled, cancel_failures: failures } = data
  const targets = new Set(scope.targets.map(db => db.name))
  if (data.status !== 'stopped' || !Number.isSafeInteger(stopped) || stopped < 0 ||
      stopped > targets.size || !map(cancelled) || !map(failures) ||
      !Object.entries(cancelled).every(([name, ids]) => targets.has(name) &&
        Array.isArray(ids) && ids.every(id => Number.isInteger(id) && id > 0))) {
    return unsure()
  }
  const uncertain = Object.keys(failures)
  if (uncertain.length) {
    const affected = uncertain.filter(name => targets.has(name))
    const known = affected.length === uncertain.length
    return { error: 'The stop is saved. pg_sage could not confirm that the running change on '
        + (known ? affected.join(', ') : 'some databases') + ' ended.',
      link: '#/changes' + (known && affected.length === 1
        ? '?database=' + encodeURIComponent(affected[0]) : '') }
  }
  const count = Object.values(cancelled).reduce((sum, actions) => sum + actions.length, 0)
  return { message: stoppedText(scope, count) }
}

async function readResult(response, action, scope) {
  let data
  try {
    data = await response.json()
  } catch (error) {
    if (!(error instanceof SyntaxError || error instanceof TypeError)) throw error
    return unsure()
  }
  if (!response.ok || !map(data)) {
    return unsure(typeof data?.error === 'string' ? data.error : '', response.status < 500)
  }
  if (action === 'stop') return receivedStop(scope, data)
  if (data.status !== 'resumed' || data.resumed !== scope.stopped.length) return unsure()
  return { message: RESUMED }
}

async function limited(url, options, ms, read) {
  const ctrl = new AbortController()
  const timeout = setTimeout(() => ctrl.abort(), ms)
  try {
    return await read(await fetch(url,
      { ...options, credentials: 'include', signal: ctrl.signal }))
  } finally {
    clearTimeout(timeout)
  }
}

async function readFlags() {
  try {
    const view = await limited('/api/v1/databases', {}, CHECK_MS,
      response => (response.ok ? response.json() : null))
    return Array.isArray(view?.databases) ? view : null
  } catch (error) {
    if (error instanceof Error || error instanceof DOMException) return null
    throw error
  }
}

const said = (what, reason) => what + (reason ? ' ' + reason : '')

function notConfirmed(action, reason) {
  const error = said('Not confirmed.', reason)
  if (action === 'resume') {
    return { error,
      guidance: 'pg_sage does not answer. Changes may still be stopped.' }
  }
  return { error, sql: STOP_SQL,
    guidance: 'pg_sage does not answer. You can stop it in the database:' }
}

// A missing row, a replacement with the same name or a redacted fleet cannot
// confirm the operation reviewed by the operator.
function matchesTargets(view, scope, action) {
  if (!view) return false
  const all = scope.all && (action === 'resume' || !scope.only)
  if (all && (view.summary?.partial || view.databases.length !== scope.targets.length)) {
    return false
  }
  const byName = new Map()
  for (const db of view.databases) {
    if (!db?.name || byName.has(db.name)) return false
    byName.set(db.name, db)
  }
  return scope.targets.every(target => {
    const row = byName.get(target.name)
    return typeof row?.emergency_stopped === 'boolean' &&
      row.database_id === target.database_id && row.registration_key === target.registration_key
  })
}

async function realState(scope, action, { reason, saved }) {
  const view = await readFlags()
  if (!matchesTargets(view, scope, action)) return notConfirmed(action, reason)
  const isStopped = db => view.databases.some(row =>
    row?.name === db.name && row.emergency_stopped === true)
  const some = scope.targets.length > 1
  if (action === 'resume') {
    const stopped = scope.targets.filter(isStopped).map(db => db.name)
    const fleet = view.summary?.fleet_stopped === true
    if (!stopped.length && !fleet) {
      return reason ? { error: reason, guidance: 'Changes are not stopped any more.' }
        : { message: RESUMED }
    }
    return { error: said('Not resumed.', reason), guidance: 'Changes are still stopped'
      + (some && stopped.length ? ' on ' + stopped.join(', ') : '') + '.' }
  }
  const running = scope.targets.filter(db => !isStopped(db)).map(db => db.name)
  if (running.length) {
    return { error: said('Not stopped.', reason), retry: true, guidance: 'Changes can still run'
      + (some && running.length < scope.targets.length ? ' on ' + running.join(', ') : '') + '.' }
  }
  if (saved) return { message: stoppedText(scope) }
  return { error: reason || 'The stop is not saved.', retry: true,
    guidance: 'Changes are stopped now, but the stop is not saved: after a restart they '
      + 'can run again.' }
}

// sendControl frees a connection, sends the reviewed request and returns
// { message } or { error, guidance, ... } for the page.
export async function sendControl(scope, action, options) {
  const path = action === 'stop' ? '/api/v1/emergency-stop' : '/api/v1/resume'
  const named = action === 'stop' && scope.only ? scope.targets[0].name
    : scope.all ? '' : scope.name
  const url = path + (named && '?database=' + encodeURIComponent(named))
  const takeBack = releaseConnections()
  try {
    await wait(RELEASE_MS)
    let result
    try {
      result = await limited(url, options, SEND_MS,
        response => readResult(response, action, scope))
    } catch (error) {
      if (!(error instanceof Error || error instanceof DOMException)) throw error
      result = unsure()
    }
    return result.unsure ? await realState(scope, action, result) : result
  } finally {
    takeBack()
  }
}
