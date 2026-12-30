import { useState } from 'react'
import { useAPI } from '../hooks/useAPI'
import { apiGet } from '../lib/api'
import { savedUpgradeLink, savedUpgradeRequest } from '../lib/upgradeHistory'
import { aliasProblem } from './databases/databaseAlias'
import { UpgradeHandoff, UpgradeSteps } from './UpgradeHandoff'
import { PlanReceipt, UpgradeSettings, UpgradeTables } from './UpgradeSettings'
import { consistentSettings, consistentTables } from './UpgradeSettingsCheck'

const rows = section => Array.isArray(section?.items) ? section.items : []

function Support({ source, database }) {
  const end = new Date(source.support?.ends)
  const { status, provider } = source.support || {}
  const version = source.major + (source.version_num ? '.' + source.version_num % 10000 : '')
  let message = 'pg_sage does not know the end date for this host.'
  if (Number.isFinite(end.getTime())) {
    const date = end.toLocaleDateString('en-GB', {
      day: 'numeric', month: 'short', year: 'numeric', timeZone: 'UTC',
    })
    if (status === 'ended') message = ['rds', 'aurora'].includes(provider)
      ? `Normal support ended on ${date}. Check your host’s extended support charges.`
      : `Version ${source.major} has had no fixes since ${date}.`
    if (status === 'supported') message = `Version ${source.major} gets fixes until ${date}.`
  }
  return <p>{database} runs Postgres {version}. {message}</p>
}

function Missing({ section, name }) {
  if (section?.state === 'known') return null
  return <p>Not checked: {name}. {section?.sqlstate === '42501'
    ? 'pg_sage does not have permission to read these.' :
    section?.reason || 'This part of the check did not return a result.'}</p>
}

function Blockers({ result }) {
  const section = result.blockers
  const checks = section?.unknown_checks ?? []
  const confirmed = section?.state === 'known' && Array.isArray(section.items) &&
    !section.items.length && Array.isArray(checks) && !checks.length &&
    [result.extension_path, result.slot_plan, result.collation_reindex]
      .every(s => s?.state === 'known') && !rows(result.extension_path).some(e => e.blocker)
  return <div className="rounded border p-4 space-y-2">
    <h3 className="font-semibold">What blocks it</h3>
    {confirmed && <p>Nothing found that blocks it.</p>}
    {rows(section).map(b => <div key={b.check} className="[overflow-wrap:anywhere]">
      <strong>{b.title}</strong>{' '}
      <p>{b.reason}</p>
    </div>)}
    <Missing section={section} name="upgrade blockers" />
    {Array.isArray(checks) && checks.map(key => <p key={key}>Not checked: {key}</p>)}
    {!confirmed && !rows(section).length && <p>Review incomplete checks before proceeding.</p>}
  </div>
}

function Care({ result }) {
  const { extension_path: ext, slot_plan: tools, collation_reindex: indexes } = result
  return <div className="rounded border p-4 space-y-2">
    <h3 className="font-semibold">What needs care</h3>
    <Missing section={ext} name="extensions" />
    {rows(ext).map(e => <p key={e.extension}>
      <strong>{e.extension}</strong> {e.installed_version} · {e.path}
      {e.blocker && ' · Blocks this upgrade'}</p>)}
    <Missing section={tools} name="synchronization tools" />
    {rows(tools).map((s, i) => <p key={i}><strong>{s.name}</strong> {s.consumer} · {s.step}</p>)}
    <Missing section={indexes} name="indexes using text sorting" />
    {rows(indexes).map((i, n) => <p key={n}><strong>{i.index}</strong> {i.reason}</p>)}
    {indexes?.skipped?.map(name => <p key={name}>Not checked: {name}</p>)}
    {result.query_time_share && <Missing section={result.query_time_share} name="query time" />}
    {!rows(ext).length && !rows(tools).length && !rows(indexes).length &&
      <p>No specific objects were listed.</p>}
  </div>
}

function Steps({ result }) {
  if (!result.checklist?.length) return <p>The upgrade steps were not returned.</p>
  return <div className="rounded border p-4 space-y-2">
    <h3 className="font-semibold">Steps</h3>
    <p>These are instructions. pg_sage will not perform the upgrade.</p>
    <UpgradeSteps items={result.checklist} />
  </div>
}

async function readBrief(url, { signal }) {
  const controller = new AbortController()
  const abort = () => controller.abort()
  signal.addEventListener('abort', abort, { once: true })
  const timer = setTimeout(abort, 30000)
  try {
    return await apiGet(url, { signal: controller.signal, cache: 'no-store' })
  } catch (error) {
    if (!signal.aborted && controller.signal.aborted) {
      throw new Error('The check did not finish. Try again.')
    }
    throw error
  } finally {
    clearTimeout(timer)
    signal.removeEventListener('abort', abort)
  }
}

const defaults = { method: 'pg_upgrade', major: '', target: '' }
const validMajor = n => Number.isSafeInteger(n) && n > 0

function matches(b, database, { method, major, target }) {
  if (b?.requested_database !== database || !validMajor(b.source?.major) ||
      !validMajor(b.target?.major) || !validMajor(b.newest_major)) return false
  const expected = major ? Number(major) : b.newest_major
  if (b.target.major !== expected || (major && expected <= b.source.major) ||
      expected > b.newest_major) return false
  const peer = b.target_database === undefined ? '' : b.target_database
  if (peer !== target) return false
  // Older servers may omit the method for the default in-place plan.
  if (b.method === undefined) return !target && !major && method === defaults.method
  return b.method === method
}

function useBrief(database, choices, history) {
  const { method, major, target } = choices
  const params = new URLSearchParams({ method })
  if (major) params.set('target_major', major)
  if (target) params.set('target_database', target)
  const base = '/api/v1/databases/' + encodeURIComponent(database) + '/upgrade-brief'
  const url = history ? null : base + '?' + params
  const { data, loading, error, errorStatus } = useAPI(url, 0, readBrief)
  if (history || loading || error) return { base, error, errorStatus }
  if (!matches(data, database, choices)) {
    return { error: 'The result did not match your upgrade choices.' }
  }
  if (!consistentSettings(data)) {
    return { error: 'The settings check does not match this plan. Check again.' }
  }
  if (!consistentTables(data)) {
    return { error: 'The table check does not match this plan. Check again.' }
  }
  return { result: data }
}

function Versions({ result }) {
  const count = result.newest_major - result.source.major
  const versions = Array.from({ length: Math.min(count, 20) }, (_, i) => result.newest_major - i)
  return versions.map(n => <option key={n}>{n}</option>)
}

function registration(member) {
  return member && [member.registration_key, member.id, member.database_id]
}

function ChooseReport({ setHistory, navigate }) {
  return <div className="space-y-2">
    <p>The database changed. Choose what to open for this database.</p>
    <div className="flex flex-wrap gap-4">
      <button type="button" className="underline" onClick={navigate || (() => setHistory(true))}>
        Open saved checklist
      </button>
      <button type="button" className="underline" onClick={() => setHistory(false)}>
        Check again
      </button>
    </div>
  </div>
}

function comparisons(members, database) {
  const unique = new Map()
  for (const member of members) {
    if (member.name === database) continue
    unique.set(member.name, unique.has(member.name) ? null : member)
  }
  return unique
}

function Filters({ choices, peers, missing, change }) {
  const { method, target } = choices
  const others = Array.from(peers.values()).filter(Boolean).map(member => member.name)
  const field = 'flex flex-wrap items-center gap-2 min-w-0 max-w-full'
  return <>
    <label className={field}>Upgrade method
      <select className="border rounded p-2 max-w-full" value={method}
        onChange={e => change({ ...choices, method: e.target.value })}>
        <option value="pg_upgrade">In place (pg_upgrade)</option>
        <option value="logical">Logical replication</option>
        <option value="blue_green">Blue/green</option>
      </select>
    </label>
    {(others.length > 0 || missing) && <label className={field}>
      Compare extensions with a database at that version
      <select className="border rounded p-2 max-w-full" value={target}
        onChange={e => change({ ...choices, target: e.target.value })}>
        {missing && <option value={target} disabled>{target}</option>}
        <option value="">No comparison</option>
        {others.map(name => <option key={name}>{name}</option>)}
      </select>
    </label>}
  </>
}

function Report({ source, members, paused, savedOnly, initial, openSaved, replaceSaved }) {
  const [choices, change] = useState(initial)
  const [attempt, setAttempt] = useState(0)
  const [history, setHistory] = useState(savedOnly || (paused ? null : false))
  // Keep intent across interrupted inventory polls, never the old result.
  if (!source) return null
  const database = source.name
  const navigate = openSaved && (() => openSaved(savedUpgradeLink(database, choices)))
  if (history === null) return <ChooseReport setHistory={setHistory} navigate={navigate} />
  const peers = comparisons(members, database)
  const { method, major, target } = choices
  const peer = peers.get(target)
  const missing = target && !peer
  if (missing && !history && !peers.has(target)) {
    change({ ...choices, target: '' })
    return null
  }
  // Remount only the request on a new choice, retry or registration.
  const request = JSON.stringify([
    database, method, major, target, attempt, registration(source), registration(peer),
  ])
  function choose(next) {
    const update = replaceSaved || (!missing && openSaved)
    if (savedOnly && update) update(savedUpgradeLink(database, next))
    else change(next)
  }
  return <div className="flex flex-wrap items-center gap-4">
    <Filters choices={choices} peers={peers} missing={missing} change={choose} />
    {missing ? <p className="w-full">
      Comparison {target} is unavailable. Use the offline copy or choose another comparison.
    </p> : <SelectedPlan key={request} database={database} choices={choices} change={change}
      navigate={navigate} history={history} setHistory={savedOnly ? undefined : setHistory}
      retry={() => setAttempt(n => n + 1)} />}
  </div>
}

function SelectedPlan({ database, choices, change, retry, history, setHistory, navigate }) {
  const { result, error, errorStatus, base } = useBrief(database, choices, history)
  const implicit = !choices.major && !choices.target && choices.method === defaults.method
  function reset() {
    if (implicit) retry()
    else change(defaults)
  }
  function open() {
    if (choices.major) change({ ...choices, major: '' })
    setHistory(true)
    retry()
  }
  function recheck() {
    setHistory(false)
    retry()
  }
  const failure = error && <p role="alert">{error}{' '}
    <button type="button" className="underline" onClick={retry}>Retry</button>
    {' '}<button type="button" className="underline" onClick={reset}>Reset choices</button>
  </p>
  const live = <LivePlan database={database} result={result} choices={choices} change={change}
    failure={failure} open={navigate || open} />
  if (history || (implicit && errorStatus === 400)) {
    return <UpgradeHandoff base={base} database={database} choices={choices} read={readBrief}
      fallback={history ? null : live} confirm={setHistory} refresh={retry}
      recheck={setHistory && recheck} />
  }
  return live
}

function LivePlan({ database, result, choices, change, failure, open }) {
  const current = result && result.newest_major <= result.source.major
  return <>
    {result && !current && <label>Target version
      <select className="ml-2 border rounded p-2" aria-label="Target version"
        value={choices.major || result.target.major}
        onChange={e => change({ ...choices, major: e.target.value, target: '' })}>
        <Versions result={result} />
      </select>
    </label>}
    {(result || failure) && <button type="button" className="underline" onClick={open}>
      Open saved checklist
    </button>}
    <div className="w-full min-w-0 space-y-4">
      {result && <Support source={result.source} database={database} />}
      {current && <p>{database} runs the newest version that pg_sage knows.</p>}
      {failure || (!result && <p role="status">Checking {database}…</p>)}
      {result && !current && <>
        <PlanReceipt result={result} />
        <p>Keep an offline copy of this checklist before the upgrade.</p>
        <Blockers result={result} />
        <UpgradeTables check={result.replica_identity} />
        <UpgradeSettings check={result.settings} />
        <Care result={result} />
        <Steps result={result} />
      </>}
    </div>
  </>
}

function usePlanScope(source, members) {
  const [scope, setScope] = useState({ name: '', names: [], paused: false })
  if (!source) return scope
  const name = source.name
  const names = members.map(member => member.name)
  const same = names.length === scope.names.length && names.every((n, i) => n === scope.names[i])
  if (scope.name === name && same) return scope
  // A picker switch between visible members can start a check. An automatic
  // singleton or a returning member needs an explicit choice first.
  const lost = scope.name !== '' && (!names.includes(scope.name) || !scope.names.includes(name))
  const next = { name, names, paused: scope.name === name ? scope.paused : lost }
  setScope(next)
  return next
}

function ChooseSavedSource({ selected }) {
  return <div className="space-y-2">
    <p>Choose a database to read its saved steps or use your offline copy.</p>
    {selected && <a className="inline-flex items-center min-h-11 underline"
      href={savedUpgradeLink(selected.name)}>Open saved checklists for {selected.name}</a>}
  </div>
}

export function UpgradePage({
  database, databases = [], savedOnly = false, route, openSaved, replaceSaved,
}) {
  const members = databases.filter(d => !aliasProblem(d?.name))
  const matches = members.filter(m => m.name === database)
  const selected = matches.length === 1 ? matches[0] : null
  const request = savedOnly && savedUpgradeRequest(route)
  const source = !savedOnly || request?.database === database ? selected : null
  const scope = usePlanScope(source, members)
  const action = savedOnly ? 'Saved checklists for' : 'Plan an upgrade of'
  const initial = request?.choices || defaults
  const savedKey = openSaved || replaceSaved ? request : initial
  const key = savedOnly ? JSON.stringify(savedKey) : 'plan-' + scope.name
  return <section className="space-y-4 text-sm max-w-3xl min-w-0 [overflow-wrap:anywhere]">
    {source ? <h2 className="text-xl font-semibold">{action} {database}</h2>
      : savedOnly ? <ChooseSavedSource selected={selected} />
        : <p>Choose a database to plan an upgrade.</p>}
    <Report key={key} savedOnly={savedOnly} initial={initial} openSaved={openSaved}
      replaceSaved={replaceSaved} source={source} members={members} paused={scope.paused} />
  </section>
}
