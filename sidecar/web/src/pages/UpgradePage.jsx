import { useState } from 'react'
import { useAPI } from '../hooks/useAPI'
import { apiGet } from '../lib/api'
import { aliasProblem } from './databases/databaseAlias'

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

function Replication({ result }) {
  const plan = result.slot_plan
  const entries = rows(plan)
  if (!entries.length) return <Missing section={plan} name="synchronization tools" />
  const listed = rows(result.blockers).some(b => b.check === 'U3' && b.reason === plan.reason)
  return <>
    {plan.state !== 'known' && !listed && <p>{plan.reason ||
      'Some replication prerequisites could not be verified.'}</p>}
    {plan.sqlstate === '42501' &&
      <p>pg_sage lacks permission to inspect all replication settings.</p>}
    {entries.length < plan.total &&
      <p>Showing {entries.length} of {plan.total} known slots and subscriptions.</p>}
    {entries.map((s, i) => <p key={i}><strong>{s.name}</strong>
      {s.plugin && ' · ' + s.plugin} · {s.consumer} · {s.step}</p>)}
  </>
}

function needsSettings(result) {
  return result.target.major >= 19 && result.settings?.status !== 'pass'
}

function settingRisk(row, blocked) {
  if (['configuration file', 'command line'].includes(row.source)) {
    return 'Startup risk if copied'
  }
  if (blocked && ['role', 'role in database', 'routine', 'database'].includes(row.source)) {
    return 'Blocks restore'
  }
  return 'Review before transferring'
}

function Settings({ result }) {
  if (!needsSettings(result)) return null
  const c = result.settings
  if (!c?.status) return <p>Settings were not checked. Review the startup configuration.</p>
  const evidence = Array.isArray(c.rows) ? c.rows : []
  const blocked = c.status === 'block'
  const heading = blocked ? 'Settings to fix before pg_upgrade' : c.status === 'warn'
    ? 'Settings to review before copying' : 'Incomplete settings check'
  return <section className="space-y-2">
    <h4 className="font-semibold">{heading}</h4>
    {!rows(result.blockers).some(b => b.check === 'U6' && b.reason === c.reason) &&
      <p>{c.reason}</p>}
    {c.sqlstate === '42501' &&
      <p>pg_sage lacks permission to inspect all settings. Verify the missing sources manually.</p>}
    {evidence.length < c.total && <p>Showing {evidence.length} of {c.total} settings.</p>}
    {evidence.length > 0 && <ul className="space-y-2">
      {evidence.map((row, i) => <li key={i} className="break-words">
        <strong>{row.name}{row.setting && ' = ' + row.setting}</strong>
        {' · '}{row.source}{row.object && row.object !== 'server' && ' · ' + row.object}
        <p>{settingRisk(row, blocked)} · {row.change}</p>
      </li>)}
    </ul>}
  </section>
}

function Blockers({ result }) {
  const section = result.blockers
  const checks = section?.unknown_checks ?? []
  const confirmed = !result.target_availability && !result.settings?.sqlstate &&
    !result.settings?.incomplete &&
    (!needsSettings(result) || result.settings?.status === 'warn') &&
    section?.state === 'known' && Array.isArray(section.items) &&
    !section.items.length && Array.isArray(checks) && !checks.length &&
    [result.extension_path, result.slot_plan, result.collation_reindex]
      .every(s => s?.state === 'known') && !rows(result.extension_path).some(e => e.blocker)
  return <div className="rounded border p-4 space-y-2">
    <h3 className="font-semibold">What blocks it</h3>
    {confirmed && (needsSettings(result)
      ? <p>No confirmed blockers. Review the settings before copying them.</p>
      : <p>Nothing found that blocks it.</p>)}
    {rows(section).map(b => <p key={b.check}><strong>{b.title}</strong> {b.reason}</p>)}
    <Missing section={section} name="upgrade blockers" />
    {Array.isArray(checks) && checks.map(key => {
      if (key === 'U6' && result.settings) return null
      if (key === 'U3' && rows(result.slot_plan).length) return null
      return <p key={key}>Not checked: {key}</p>
    })}
    {!confirmed && !rows(section).length && <p>Review incomplete checks before proceeding.</p>}
  </div>
}

function Care({ result }) {
  const { extension_path: ext, slot_plan: tools, collation_reindex: indexes } = result
  return <div className="rounded border p-4 space-y-2">
    <h3 className="font-semibold">What needs care</h3>
    <Settings result={result} />
    <Missing section={ext} name="extensions" />
    {rows(ext).map(e => <p key={e.extension}>
      <strong>{e.extension}</strong> {e.installed_version} · {e.path}
      {e.blocker && ' · Blocks this upgrade'}</p>)}
    <Replication result={result} />
    <Missing section={indexes} name="indexes using text sorting" />
    {rows(indexes).map((i, n) => <p key={n}><strong>{i.index}</strong> {i.reason}</p>)}
    {indexes?.skipped?.map(name => <p key={name}>Not checked: {name}</p>)}
    {result.query_time_share && <Missing section={result.query_time_share} name="query time" />}
    {!needsSettings(result) && !rows(ext).length && !rows(tools).length && !rows(indexes).length &&
      <p>No specific objects were listed.</p>}
  </div>
}

function Steps({ result }) {
  if (!result.checklist?.length) return <p>The upgrade steps were not returned.</p>
  return <div className="rounded border p-4 space-y-2">
    <h3 className="font-semibold">Steps</h3>
    <p>These are instructions. pg_sage will not perform the upgrade.</p>
    <ol className="list-decimal pl-5 space-y-2">{result.checklist.map(step =>
      <li key={step.order}>
        <strong>{step.step === 'post_upgrade' ? 'Afterwards' : step.title}</strong>
        {' · '}{step.owner === 'operator' ? 'You' : step.owner}<p>{step.detail}</p>
      </li>)}</ol>
  </div>
}

async function readBrief(url, { signal }) {
  const controller = new AbortController()
  const abort = () => controller.abort()
  signal.addEventListener('abort', abort, { once: true })
  const timer = setTimeout(abort, 30000)
  try {
    return await apiGet(url, { signal: controller.signal })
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

function useBrief(database, major, target) {
  const params = new URLSearchParams()
  if (major) params.set('target_major', major)
  if (target) params.set('target_database', target)
  const base = '/api/v1/databases/' + encodeURIComponent(database) + '/upgrade-brief'
  const url = params.size ? base + '?' + params : base
  const { data: b, loading, error, refetch } = useAPI(url, 0, readBrief)
  if (loading || error) return { error, refetch }
  if (b?.requested_database !== database || !Number.isInteger(b.source?.major) ||
    !Number.isInteger(b.target?.major) || !Number.isInteger(b.newest_major) ||
    (major && b.target.major !== Number(major)) || (b.target_database || '') !== target) {
    return { error: 'The result did not match this database or version.', refetch }
  }
  return { result: b }
}

function Report({ database, others }) {
  const [major, setMajor] = useState('')
  const [target, setTarget] = useState('')
  const { result, error, refetch } = useBrief(database, major, target)
  if (error) return <p role="alert">{error}{' '}
    <button type="button" className="underline" onClick={() => refetch()}>Retry</button>
    {' '}<button type="button" className="underline"
      onClick={() => { if (!major && !target) refetch(); setMajor(''); setTarget('') }}>Reset choices</button>
  </p>
  if (!result) return <p role="status">Checking {database}…</p>
  const newest = result.newest_major
  const count = newest - result.source.major
  const versions = Array.from({ length: Math.max(0, Math.min(count, 20)) }, (_, i) => newest - i)
  return <>
    <Support source={result.source} database={database} />
    {count <= 0 ? <p>{database} runs the newest version that pg_sage knows.</p> : <>
      <div className="flex flex-wrap items-center gap-4">
        <label>Target version
          <select className="ml-2 border rounded p-2" aria-label="Target version"
            value={major || result.target.major}
            onChange={e => { setMajor(e.target.value); setTarget('') }}>
            {versions.map(n => <option key={n}>{n}</option>)}
          </select>
        </label>
        {others.length > 0 && <label>Compare extensions with a database at that version
          <select className="ml-2 border rounded p-2" value={target}
            onChange={e => setTarget(e.target.value)}>
            <option value="">No comparison</option>
            {others.map(name => <option key={name}>{name}</option>)}
          </select>
        </label>}
      </div>
      {result.store_error && <p role="status">Could not save this report. Results are shown below.</p>}
      <p>These checks cover {database}. Check every database on this server before upgrading.</p>
      {result.target_availability && <p role="status">{result.target_availability}</p>}
      <Blockers result={result} /><Care result={result} /><Steps result={result} />
    </>}
  </>
}

export function UpgradePage({ database, databases = [] }) {
  const names = databases.map(d => d.name).filter(n => !aliasProblem(n))
  if (!names.includes(database)) return <p>Choose a database to plan an upgrade.</p>
  return <section className="space-y-4 text-sm max-w-3xl">
    <h2 className="text-xl font-semibold">Plan an upgrade of {database}</h2>
    <Report key={database} database={database} others={names.filter(n => n !== database)} />
  </section>
}
