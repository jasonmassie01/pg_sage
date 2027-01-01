import { useState } from 'react'
import { savedUpgradeLink, savedUpgradeRequest } from '../lib/upgradeHistory'
import { aliasProblem } from './databases/databaseAlias'
import { UpgradeHandoff } from './UpgradeHandoff'
import { PlanReceipt } from './UpgradeSettings.jsx'
import { CurrentVersion, Support } from './UpgradeVersion'
import { CheckButtons, UpgradeResults } from './UpgradeResults'
import { readBrief } from '../lib/upgradeBrief'
import { defaults, useUpgradeBrief } from './useUpgradeBrief'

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

function Filters({ choices, peers, missing, change, stale }) {
  const { method, target } = choices
  const others = Array.from(peers.values()).filter(Boolean).map(member => member.name)
  const field = 'flex flex-wrap items-center gap-2 min-w-0 max-w-full'
  return <>
    <label className={field}>Upgrade method
      <select className="border rounded p-2 max-w-full" value={method} disabled={stale}
        onChange={e => change({ ...choices, method: e.target.value })}>
        <option value="pg_upgrade">In place (pg_upgrade)</option>
        <option value="logical">Logical replication</option>
        <option value="blue_green">Blue/green</option>
      </select>
    </label>
    {(others.length > 0 || missing) && <label className={field}>
      Compare extensions with a database at that version
      <select className="border rounded p-2 max-w-full" value={target} disabled={stale}
        onChange={e => change({ ...choices, target: e.target.value })}>
        {missing && <option value={target} disabled>{target}</option>}
        <option value="">No comparison</option>
        {others.map(name => <option key={name}>{name}</option>)}
      </select>
    </label>}
  </>
}

function Report({ source, members, paused, savedOnly, initial, openSaved, replaceSaved, stale }) {
  const [choices, change] = useState(initial)
  const [attempt, setAttempt] = useState(0)
  const [history, setHistory] = useState(savedOnly || (paused ? null : false))
  // Retain saved filters across interrupted polls but discard the selected revision.
  if (!source || (stale && history !== false)) return null
  const database = source.name
  const navigate = openSaved && (() => openSaved(savedUpgradeLink(database, choices)))
  if (history === null) return <ChooseReport setHistory={setHistory} navigate={navigate} />
  const peers = comparisons(members, database)
  const { method, major, target, removed } = choices
  const peer = peers.get(target)
  const missing = target && !peer
  if (missing && !history && !peers.has(target)) {
    change({ method, major, target: '', removed: method === defaults.method && target })
    return null
  }
  if (removed) return <p role="alert">{removed} is no longer available for comparison.{' '}
    <button type="button" className="underline" disabled={stale}
      onClick={() => change({ method, major, target: '' })}>Check without comparison</button></p>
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
    <Filters choices={choices} peers={peers} missing={missing} change={choose} stale={stale} />
    {missing ? <p className="w-full">
      Comparison {target} is unavailable. Use the offline copy or choose another comparison.
    </p> : <SelectedPlan key={request} database={database} choices={choices} change={change}
      navigate={navigate} history={history} setHistory={savedOnly ? undefined : setHistory}
      stale={stale} retry={() => setAttempt(n => n + 1)} />}
  </div>
}

function SelectedPlan({ database, choices, change, retry, history, setHistory, navigate, stale }) {
  const brief = useUpgradeBrief(database, choices, history, stale)
  const { result, error, errorStatus, base, refetch } = brief
  const implicit = !choices.major && !choices.target && choices.method === defaults.method
  function reset() {
    if (implicit) return result ? refetch() : retry()
    change(defaults)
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
    {choices.target && <>Comparing with {choices.target}. </>}
    {result && <strong>Previous results for {database} (PostgreSQL {result.source.major} to
      {' '}{result.target.major}) are out of date. </strong>}
    <CheckButtons refetch={result ? refetch : retry} retry locked={stale} reset={reset} />
  </p>
  const live = <LivePlan database={database} brief={brief} choices={choices} change={change}
    failure={failure} stale={stale} open={navigate || open} />
  if (history || (!stale && implicit && !result && errorStatus === 400)) {
    return <UpgradeHandoff base={base} database={database} choices={choices} read={readBrief}
      fallback={history ? null : live} onMatch={setHistory} refresh={retry}
      recheck={setHistory && recheck} />
  }
  return live
}

function LivePlan({ database, brief, choices, change, failure, open, stale }) {
  const { result, versions, refreshing, refetch } = brief
  const historical = stale || refreshing || Boolean(failure)
  const current = result && !versions.length
  return <>
    {result && !current && <label>Target version
      <select className="ml-2 border rounded p-2" aria-label="Target version"
        value={choices.major || result.target.major} disabled={stale}
        onChange={e => change({ ...choices, major: e.target.value, target: '' })}>
        {versions.map(n => <option key={n}>{n}</option>)}
      </select>
    </label>}
    {(result || failure) && !stale && <button type="button" className="underline" onClick={open}>
      Open saved checklist
    </button>}
    <div className="w-full min-w-0 space-y-4">
      {refreshing && <p role="status">Checking {database} again. Earlier results may be stale.</p>}
      {result && !historical && <Support source={result.source} database={database} />}
      {current && !historical && <CurrentVersion result={result} database={database} />}
      {failure || (!result && <p role="status">Checking {database}…</p>)}
      {result && !current && <>
        {!historical && <PlanReceipt result={result} />}
        {!historical && <p>Keep an offline copy of this checklist before the upgrade.</p>}
        <UpgradeResults result={result} refetch={refetch} stale={historical} />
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
  database, databases, savedOnly = false, route, openSaved, replaceSaved,
  inventoryError, retryInventory,
}) {
  const [confirmed, setConfirmed] = useState()
  const stale = Boolean(inventoryError)
  if (!stale && (confirmed?.rows !== databases || confirmed?.database !== database)) {
    setConfirmed({ database, rows: databases })
  }
  const retained = confirmed?.database === database ? confirmed?.rows : null
  const members = ((stale ? retained : databases) || []).filter(d => !aliasProblem(d?.name))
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
    {stale && <p role="status">Database inventory unavailable.{' '}
      {retryInventory && <button type="button" className="underline"
        onClick={() => retryInventory()}>Refresh database list</button>}</p>}
    {source ? <h2 className="text-xl font-semibold">{action} {database}</h2>
      : savedOnly ? <ChooseSavedSource selected={selected} />
        : <p>Choose a database to plan an upgrade.</p>}
    <Report key={key} savedOnly={savedOnly} initial={initial} openSaved={openSaved} stale={stale}
      replaceSaved={replaceSaved} source={source} members={members} paused={scope.paused} />
  </section>
}
