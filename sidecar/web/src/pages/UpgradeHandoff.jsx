import { useEffect, useState } from 'react'
import { useAPI } from '../hooks/useAPI'
import { validHandoff } from './UpgradeHandoffCheck'

export function UpgradeSteps({ items, historical = false }) {
  return <ol className="list-decimal pl-5 space-y-2">{items.map(step =>
    <li key={step.order}>
      <strong className="whitespace-pre-wrap">
        {!historical && step.step === 'post_upgrade' ? 'Afterwards' : step.title}
      </strong>
      {' · '}{step.owner === 'operator' ? 'You' : step.owner}
      <p className="whitespace-pre-wrap break-words">{step.detail}</p>
    </li>)}</ol>
}

function Revision({ item }) {
  return <p>
    PostgreSQL {item.source_major} → {item.target_major}
    {' · '}<time dateTime={item.stored_at}>{item.stored_at}</time>
  </p>
}

function SavedList({ data, select }) {
  if (!data.revisions.length) return <p>No matching saved checklist.</p>
  return <>
    <p>
      Choose a revision to inspect. pg_sage checks its contents when you open it.
      {data.more && ' Only the ten newest are shown.'}
    </p>
    <ul className="space-y-3">{data.revisions.map(item =>
      <li className="border rounded p-3 space-y-2" key={item.id}>
        <Revision item={item} />
        <button type="button" className="underline" onClick={() => select({ list: data, item })}>
          Open revision {item.id}
        </button>
      </li>)}</ul>
  </>
}

function SavedPlan({ data, select }) {
  const current = data.current_major === data.newest_major
  const item = data.revisions[0]
  return <>
    <p>
      {data.requested_database} connects to{' '}
      <bdi className="whitespace-pre-wrap">{data.database}</bdi> on PostgreSQL {data.current_major}.
      {current && ' This is the newest version pg_sage knows.'}
    </p>
    <p>Method {data.method} · {data.target_database
      ? 'Compared with ' + data.target_database : 'No comparison'}</p>
    {data.checklist ? <div className="space-y-2">
      <h4 className="font-semibold">Saved revision {item.id}</h4>
      <Revision item={item} />
      <UpgradeSteps items={data.checklist} historical />
    </div> : <SavedList data={data} select={select} />}
  </>
}

function useHandoff({ base, database, choices, read }, selected) {
  const params = new URLSearchParams({ view: 'handoff', method: choices.method })
  if (choices.target) params.set('target_database', choices.target)
  if (selected) params.set('revision', selected.item.id)
  const { data, loading, error } = useAPI(base + '/history?' + params, 0, read)
  if (loading || error) return { loading, error }
  if (!validHandoff(data, database, choices, selected)) {
    return { error: selected
      ? 'This copy does not match the revision you chose. Refresh the list before trying again.'
      : 'The server did not return a matching checklist history. Check the database and method.' }
  }
  return { data }
}

export function UpgradeHandoff(props) {
  const { fallback, confirm, recheck, refresh } = props
  const [selected, select] = useState(null)
  const { data, loading, error } = useHandoff(props, selected)
  // Only a matching list from the newest known major can explain an implicit 400.
  // Keep the same mounted list when switching the shared controls to history mode.
  const confirmed = data && data.current_major === data.newest_major
  useEffect(() => {
    if (fallback && confirmed) confirm(true)
  }, [fallback, confirmed, confirm])
  if (fallback && loading) return <p role="status">Checking for saved steps…</p>
  if (fallback && !confirmed) return fallback
  return <section className="w-full min-w-0 space-y-3 [overflow-wrap:anywhere]">
    <div className="flex flex-wrap items-center justify-between gap-2">
      <h3 className="font-semibold">Saved upgrade checklists</h3>
      {recheck && <button type="button" className="underline" onClick={recheck}>
        Check again
      </button>}
    </div>
    <p className="rounded border p-3">
      <strong>Historical only.</strong> A saved checklist cannot prove what ran.
      A copy or restore can carry the same history. Verify the server before using these steps.
    </p>
    {loading && <p role="status">Looking for saved steps…</p>}
    {error && <p role="alert">{error}</p>}
    {error && <p>Use your offline copy if you cannot open the saved steps here.</p>}
    {data && <SavedPlan data={data} select={select} />}
    {!loading && <button type="button" className="underline" onClick={refresh}>
      Refresh list
    </button>}
  </section>
}
