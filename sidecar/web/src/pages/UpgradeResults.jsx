import { useState } from 'react'
import { CopyHelp } from './UpgradeVersion'
import { UpgradePublisher } from './UpgradePublisher'
import { publisherStep, reviewPublisher } from './UpgradePublisherCheck'
import { clusterStatus } from './upgradeCluster'
import { objectStatus } from './upgradeObjects'
import { settingsStatus } from './upgradeSettings.js'
import { UpgradeSettings } from './UpgradeSettings.jsx'
import { UpgradeSteps } from './UpgradeHandoff'

const rows = section => Array.isArray(section?.items) ? section.items : []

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
      {s.kind === 'subscription' && <SubscriberState enabled={s.enabled} />}
      {s.plugin && ' · ' + s.plugin} · {s.consumer} · {s.step}</p>)}
  </>
}

function SubscriberState({ enabled }) {
  if (typeof enabled !== 'boolean') return ' · Verify subscription state'
  return enabled ? ' · Enabled subscription' : ' · Disabled subscription'
}

function needsSettings(result) {
  return result.settings.status !== 'pass'
}

const lockSetting = 'max_locks_per_transaction'

function settingRisk(row, blocked) {
  if (row.name === lockSetting) return 'Check shared lock capacity'
  if (['configuration file', 'command line'].includes(row.source)) {
    return 'Startup risk if copied'
  }
  if (blocked && ['role', 'role in database', 'routine', 'database'].includes(row.source)) {
    return 'Blocks restore'
  }
  return 'Review before transferring'
}

function Settings({ result }) {
  if (result.settings.title) return <UpgradeSettings check={result.settings} />
  if (!needsSettings(result)) return null
  const c = result.settings
  const evidence = c.rows
  const blocked = c.status === 'block'
  const summaries = rows(result.blockers).filter(b => b?.check === 'U6').map(b => b.reason)
  const showReason = c.reason && !summaries.includes(c.reason) &&
    !evidence.some(r => r.change === c.reason)
  if (showReason) summaries.push(c.reason)
  const lockAdvice = new Set()
  function advice(row) {
    const risk = settingRisk(row, blocked)
    if (row.name === lockSetting) {
      if (lockAdvice.has(row.change)) return null
      lockAdvice.add(row.change)
      if (summaries.some(s => typeof s === 'string' && s.includes(row.change))) return <p>{risk}</p>
    }
    return <p>{risk}{row.change && ' · ' + row.change}</p>
  }
  const heading = blocked ? 'Settings to fix before pg_upgrade' : c.status === 'warn'
    ? 'Settings to review before copying' : 'Settings to verify'
  return <section className="space-y-2">
    <h4 className="font-semibold">{heading}</h4>
    {showReason && <p>{c.reason}</p>}
    {!c.reason && !evidence.length && !c.total &&
      <p>Review the startup configuration and stored defaults.</p>}
    {c.sqlstate === '42501' &&
      <p>pg_sage lacks permission to inspect all settings. Verify the missing sources manually.</p>}
    {c.total > 0 && !evidence.length &&
      <p>{c.total} reported {c.total === 1 ? 'setting' : 'settings'}. No sample available.</p>}
    {evidence.length > 0 && evidence.length < c.total &&
      <p>Showing {evidence.length} of {c.total} settings.</p>}
    {evidence.length > 0 && <ul className="space-y-2">
      {evidence.map((row, i) => <li key={i} className="break-words">
        <strong>{row.name}{row.setting && ' = ' + row.setting}</strong>
        {row.source && ' · ' + row.source}
        {row.object && row.object !== 'server' && ' · ' + row.object}
        {advice(row)}
      </li>)}
    </ul>}
  </section>
}

function defaultBlocker(total) {
  if (total === null) return 'The upgrade is blocked by database defaults elsewhere on the server.'
  if (total === 1) return 'A default in another database blocks this upgrade.'
  return `${total} incompatible defaults in other databases block this upgrade.`
}

function ClusterSettings({ cluster }) {
  const { blocked, groups, confirmedTotal, routines, checkDefaults } = cluster
  return <section aria-label="Settings across the server"
    className="space-y-2 [overflow-wrap:anywhere]">
    <h3 className="font-semibold">Settings across the server</h3>
    {blocked && <p><strong>{defaultBlocker(confirmedTotal)}</strong></p>}
    {groups.length > 0 && confirmedTotal === null &&
      <p>Verify these reported defaults before upgrading.</p>}
    {groups.length > 0 && <ul>{groups.map(({ name, count }) =>
      <li key={name}><code>{name}</code> × {count}</li>)}</ul>}
    {routines ? <p>{routines}</p> : <p>Could not verify settings across the server.
      Check each database before upgrading.</p>}
    {checkDefaults && <p>Check the defaults in each database too.</p>}
  </section>
}

function blockersCleared(result, cluster, objects) {
  if (objects && !objects.pass) return false
  const section = result.blockers
  const checks = section?.unknown_checks ?? []
  return (!cluster || cluster.pass) && !result.settings.incomplete &&
    !hasTextReview(result.collation_reindex) &&
    !result.target_availability && ['pass', 'warn'].includes(result.settings.status) &&
    section?.state === 'known' && Array.isArray(section.items) &&
    !section.items.length && Array.isArray(checks) && !checks.length &&
    [result.extension_path, result.slot_plan, result.collation_reindex]
      .every(s => s?.state === 'known') && !rows(result.extension_path).some(e => e.blocker)
}

function ClearSummary({ result, cluster }) {
  if (reviewPublisher(result)) {
    const review = needsSettings(result) ? 'publisher writes and settings' : 'publisher writes'
    return <p>No confirmed blockers. Review {review} before copying.</p>
  }
  if (cluster) return <p>{cluster.recheck ? 'Earlier' : 'The'} checks for
    {' '}{result.requested_database} found no blockers.
    {needsSettings(result) && ' Review the settings before copying them.'}</p>
  return needsSettings(result)
    ? <p>No confirmed blockers. Review the settings before copying them.</p>
    : <p>Nothing found that blocks it.</p>
}

export function CheckButtons({ refetch, retry, reset, locked }) {
  const [checking, setChecking] = useState(false)
  const label = retry ? 'Retry' : 'Run a new check'
  function run() {
    setChecking(true)
    return Promise.resolve(refetch()).finally(() => setChecking(false))
  }
  return <>
    <button type="button" className="underline" disabled={checking || locked} onClick={run}>
      {checking ? 'Checking…' : label}
    </button>
    {retry && <button type="button" className="ml-2 underline" disabled={checking || locked}
      onClick={reset || run}>Reset choices</button>}
  </>
}

function Recheck({ refetch, cluster, objects, settings }) {
  const checks = []
  if (cluster?.databaseStates) checks.push('database connection states')
  if (cluster?.databaseOID && !objects?.oidFailure) checks.push('conflicts with postgres at OID 5')
  return <p>
    {settings && 'The settings check is incomplete. '}
    {checks.length > 0 && <>This report does not confirm checks for {checks.join(' or ')}.{' '}</>}
    {refetch && <CheckButtons refetch={refetch} />}</p>
}

function UnverifiedChecks({ result, cluster, objects }) {
  const checks = result.blockers?.unknown_checks ?? []
  return checks.map(key => {
    if (key === 'cluster_settings' || (objects && key === 'pg19_objects')) return null
    if (key === 'U6' && !result.settings.title) return null
    if (key === 'U6' && result.settings.incomplete && result.settings.total > 0) {
      return <p key={key}>Incomplete: U6</p>
    }
    if (key === 'U1' && cluster && !result.replica_identity) {
      return <p key={key}>Unverified checks include U1.</p>
    }
    if (key === 'U2' && rows(result.extension_path).length) {
      return <p key={key}>Confirm extension compatibility on the intended deployment.</p>
    }
    if (key === 'U3' && rows(result.slot_plan).length) return null
    if (key === 'U5' && hasTextReview(result.collation_reindex)) {
      return <p key={key}>Verify the text dependencies below before proceeding.</p>
    }
    return <p key={key}>Not checked: {key}</p>
  })
}

function Blockers({ result, cluster, objects, clear, refetch }) {
  const section = result.blockers
  const showReason = !cluster && (!result.settings.incomplete ||
    (typeof section?.reason === 'string' && section.reason.startsWith('Verify ')))
  const items = rows(section).filter(b => b && b.check !== 'cluster_settings' &&
    (!objects || b.check !== 'pg19_objects'))
  const coverage = cluster && <ClusterSettings cluster={cluster} />
  const localFirst = cluster && !cluster.pass && (items.length > 0 || objects?.blocked)
  return <div className="rounded border p-4 space-y-2">
    {!localFirst && coverage}
    <h3 className="font-semibold">What blocks it</h3>
    {clear && <ClearSummary result={result} cluster={cluster} />}
    {items.map(b => <div key={b.check} className="[overflow-wrap:anywhere]">
      <strong>{b.title}</strong> <p>{b.reason}</p>
    </div>)}
    {objects?.blocked &&
      <p className="whitespace-pre-wrap [overflow-wrap:anywhere]">
        <strong>Objects that block PostgreSQL 19</strong> {objects.reason}</p>}
    {localFirst && coverage}
    {cluster?.blocked && <p>Fix the incompatible defaults before running pg_upgrade.</p>}
    {objects?.incomplete && <p>The PostgreSQL 19 object check is incomplete.
      {' '}{objects.gap || 'Verify the objects on a full copy.'}</p>}
    {(cluster?.recheck || result.settings.incomplete) &&
      <Recheck refetch={refetch} cluster={cluster} objects={objects}
        settings={result.settings.incomplete && !result.settings.title} />}
    {section?.state === 'unknown'
      ? <p>Checks incomplete.{showReason && section.reason && ' ' + section.reason}</p>
      : <Missing section={section} name="upgrade blockers" />}
    <UnverifiedChecks result={result} cluster={cluster} objects={objects} />
    {!clear && !result.settings.incomplete && !cluster?.blocked && (!objects || objects.pass) &&
      !items.length && section?.state !== 'unknown' &&
      <p>Review incomplete checks before proceeding.</p>}
  </div>
}

function hasTextReview(plan) {
  return plan?.review_total > 0 || (Array.isArray(plan?.review) && plan.review.length > 0)
}

function TextReview({ plan }) {
  if (!hasTextReview(plan)) return null
  const review = Array.isArray(plan.review) ? plan.review : []
  return <section className="space-y-2">
    <h4 className="font-semibold">Text dependencies to verify on a copy</h4>
    <p>These objects use text. Check their results before deciding whether to rebuild.</p>
    {review.length < plan.review_total &&
      <p>Showing {review.length} of {plan.review_total}. Check the remaining objects too.</p>}
    <ul className="space-y-2">{review.map(item =>
      <li key={item.kind + '/' + item.name} className="break-words">
        <strong>{item.name}</strong> · {item.kind}
        <p>{item.reason}</p>
      </li>)}</ul>
  </section>
}

function hasDrift(plan) {
  return plan?.drift_total > 0 || (Array.isArray(plan?.drift) && plan.drift.length > 0)
}

function CollationChanges({ plan }) {
  if (!hasDrift(plan)) return null
  const entries = Array.isArray(plan.drift) ? plan.drift : []
  return <section className="space-y-2">
    <h4 className="font-semibold">Changed collation versions</h4>
    {entries.length < plan.drift_total &&
      <p>Showing {entries.length} of {plan.drift_total}. Check the remaining collations too.</p>}
    <ul>{entries.map(d =>
      <li key={d.kind + '/' + d.name} className="whitespace-pre-wrap break-words">
        <strong>{d.name}</strong> · {d.kind} · recorded {d.recorded || 'unavailable'} ·
        {' '}actual {d.actual || 'unavailable'}
      </li>)}</ul>
    <p>Verify all dependent objects before recording a new version.</p>
  </section>
}

function TextRisks({ plan }) {
  const indexes = rows(plan)
  const columns = Array.isArray(plan?.stored) ? plan.stored : []
  return <>
    {plan?.inventory_complete || plan?.state === 'known'
      ? plan.reason && <p>{plan.reason}</p>
      : <Missing section={plan} name="text and collation risks" />}
    <CollationChanges plan={plan} />
    {indexes.length > 0 && <h4 className="font-semibold">Indexes to check</h4>}
    {(plan?.at_least || indexes.length < plan?.total) &&
      <p>Showing {indexes.length} of {plan.at_least && 'at least '}{plan.total} indexes.
        Review the full index list before cutover.</p>}
    {indexes.map(i => <p key={i.index}><strong>{i.index}</strong> {i.reason}
      {i.action === 'verify_text_index' && ' Compare indexed results with a heap scan.'}
    </p>)}
    {columns.length > 0 && <section>
      <h4 className="font-semibold">Stored search values</h4>
      {columns.length < plan.stored_total &&
        <p>Showing {columns.length} of {plan.stored_total} columns.</p>}
      <ul>{columns.map(v => <li key={v.column}>
        <strong>{v.column}</strong>{v.storage && ' · ' + v.storage}
      </li>)}</ul>
      {[...new Set(columns.map(v => v.reason))].map(reason => <p key={reason}>{reason}</p>)}
    </section>}
    <TextReview plan={plan} />
    {plan?.skipped?.map(name => <p key={name}>Does not apply here · {name}</p>)}
  </>
}

function ObjectEvidence({ objects, database }) {
  if (!objects) return null
  const { groups, shown, total } = objects
  return <section aria-label="PostgreSQL 19 objects" className="space-y-2 [overflow-wrap:anywhere]">
    <h4 className="font-semibold">PostgreSQL 19 objects</h4>
    <p>pg_sage checks casts and btree_gist indexes in {database} only.
      Check them in each source database.</p>
    {total > shown && <p>{shown > 0 ? `Showing ${shown} of ${total} reported objects.`
      : `${total} reported ${total === 1 ? 'object' : 'objects'}. No sample available.`}
      {' '}Review the full list before upgrading.</p>}
    {groups.map(({ label, count, names }) => <div key={label}>
      <strong>{label}{count !== null && ` (${count})`}</strong>
      {names.length > 0 && <ul>{names.map((name, i) =>
        <li key={i}><code className="whitespace-pre-wrap">{name}</code></li>)}</ul>}
    </div>)}
  </section>
}

function Care({ result, cluster, objects }) {
  const gaps = result.blockers?.unknown_checks ?? []
  const { extension_path: ext, slot_plan: tools, collation_reindex: indexes } = result
  return <div className="rounded border p-4 space-y-2">
    <h3 className="font-semibold">What needs care</h3>
    <UpgradePublisher check={result.replica_identity} />
    <Settings result={result} />
    <ObjectEvidence objects={objects} database={result.requested_database} />
    <Missing section={ext} name="extensions" />
    {ext?.state === 'known' && rows(ext).length > 0 && ext.reason && <p>{ext.reason}</p>}
    {rows(ext).map(e => <p key={e.extension}>
      <strong>{e.extension}</strong> {e.installed_version} · {e.path}
      {e.blocker && ' · Blocks this upgrade'}</p>)}
    <Replication result={result} />
    <TextRisks plan={indexes} />
    {result.query_time_share && <Missing section={result.query_time_share} name="query time" />}
    {Array.isArray(gaps) && !gaps.includes('U1') && !reviewPublisher(result) &&
      !objects && result.replica_identity?.status !== 'block' && !needsSettings(result) &&
      !rows(ext).length && !rows(tools).length && !rows(indexes).length &&
      !indexes?.stored?.length && !hasTextReview(indexes) && !hasDrift(indexes) &&
      <p>{cluster ? 'No local objects were listed for review.'
        : 'No specific objects were listed.'}</p>}
  </div>
}

// A stored checklist can predate the structured incomplete-check fields.
// Only repeat its clean summary when all of the current evidence agrees.
function stepDetail(step, cluster, clear, result) {
  if (step.step !== 'resolve_blockers') return step.detail
  const { settings, replica_identity: check, blockers } = result
  const action = (settings.title || !cluster || check) &&
    (rows(blockers).length || blockers?.unknown_checks?.length) &&
    !/no blockers found|upgrade is safe|cluster_settings|pg19_objects/i.test(step.detail)
  if (reviewPublisher(result)) {
    if (action || (!cluster && !settings.incomplete)) return publisherStep(step.detail, check)
    const prior = settings.reason && step.detail.includes(settings.reason) ? settings.reason : ''
    return publisherStep(prior, check)
  }
  if (action) return step.detail
  if (cluster || settings.incomplete) {
    const gaps = blockers?.unknown_checks
    if (!check && Array.isArray(gaps) && gaps.includes('U1')) {
      return 'Verify U1. Resolve the issues above and run the checks again.'
    }
    if (clear && cluster.recheck) {
      return 'Complete the missing checks before you rehearse on a full copy.'
    }
    if (clear) return 'Rehearse the upgrade on a full copy.'
    return 'Resolve the issues above and run the checks again.'
  }
  if (!clear && /no blockers found/i.test(step.detail)) {
    return 'Check the unresolved items above before continuing.'
  }
  return step.detail
}

function Steps({ result, cluster, clear }) {
  if (!result.checklist?.length) return <p>The upgrade steps were not returned.</p>
  const items = result.checklist.map(step => ({
    ...step, detail: stepDetail(step, cluster, clear, result),
  }))
  return <div className="rounded border p-4 space-y-2">
    <h3 className="font-semibold">Steps</h3>
    <p>These are instructions. pg_sage will not perform the upgrade.</p>
    <UpgradeSteps items={items} />
  </div>
}

export function UpgradeResults({ result: brief, refetch, stale }) {
  const settings = brief.settings?.title ? brief.settings : settingsStatus(brief)
  const result = { ...brief, settings }
  const cluster = clusterStatus(result)
  const objects = cluster && objectStatus(result)
  const clear = blockersCleared(result, cluster, objects)
  if (stale && clear) return null
  return <>
    {cluster
      ? <p>pg_upgrade moves every database on this server.
        This report starts with {result.requested_database}.</p>
      : <p>These checks cover {result.requested_database}.
        Check every database on this server before upgrading.</p>}
    {!stale && result.target_availability && <p role="status">{result.target_availability}</p>}
    <Blockers result={result} cluster={cluster} objects={objects} clear={clear}
      refetch={stale ? null : refetch} />
    {!stale && cluster && !cluster.pass && <CopyHelp result={result} />}
    <Care result={result} cluster={cluster} objects={objects} />
    {!stale && <Steps result={result} cluster={cluster} clear={clear} />}
  </>
}
