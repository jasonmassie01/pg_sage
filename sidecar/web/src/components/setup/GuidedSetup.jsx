import { useState } from 'react'
import { BackupAnswer } from '../BackupAnswer'
import { useAPI } from '../../hooks/useAPI'
import { apiSend } from '../../lib/api'
import { PermissionControl } from '../../pages/autonomy/PermissionControl'
import { ChannelStep } from './ChannelStep'
import { ConnectStep } from './ConnectStep'
import { DoctorReport } from './DoctorReport'
import { useDoctor } from './doctor'

const reasons = {
  access: 'Some checks or changes may be unavailable until access is granted.',
  backup: 'You will not have a confirmed backup plan or restore reminder.',
  permission: 'Your existing permission setting stays in effect.',
  reach: 'You may miss urgent problems when you are away from pg_sage.',
}

function Access({ database, refresh }) {
  const doctor = useDoctor(database)
  return <div className="space-y-3">
    <p>Give access only for the work you want pg_sage to do. The checks below describe
      the monitoring user. A separate user for changes can have different access.</p>
    <p>Watch only needs no access to make changes. Other options check table ownership
      and schema access here. Each proposed change has its own checks before approval.</p>
    <DoctorReport database={database} doctor={doctor} />
    <button type="button" className="underline min-h-11" disabled={doctor.loading}
      onClick={() => { doctor.retry(); refresh() }}>I ran it, check again</button>
  </div>
}

function Body({ step, user, db, done, refresh, registered, onChanged }) {
  switch (step) {
    case 'connect': return <ConnectStep database={db} connected={done} guided
      onDone={db ? refresh : registered} />
    case 'access': return <Access database={db} refresh={refresh} />
    case 'backup': return <BackupAnswer database={db} canEdit={user?.role === 'admin'} />
    case 'permission': return <PermissionControl database={db} user={user} onSaved={refresh}
      onChanged={onChanged} />
    case 'reach': return <ChannelStep configured={done} onDone={refresh} />
  }
}

function StepList({ steps, open, db, busy, change }) {
  return <ol className="flex flex-wrap gap-2" aria-label="Setup steps">
    {steps.map((step, i) => <li key={step.id}>
      <button className="text-left rounded border px-3 min-h-11" type="button"
        disabled={busy || (!db && i > 0)} aria-current={open === i ? 'step' : undefined}
        onClick={() => change(i)}>
        {i + 1}. {step.title}
        <span className="block text-xs">{step.state === 'done' ? 'Done' :
          step.state === 'skipped' ? 'Skipped' : 'To do'}</span>
      </button>
    </li>)}
  </ol>
}

function useStepProgress(database, registration, refresh) {
  const [state, set] = useState({})
  function change(i) { set({ i }) }
  async function skip(step) {
    if (state.busy) return
    set({ ...state, busy: true, error: null })
    try {
      const v = await apiSend('POST', '/api/v1/setup/skip', {
        database, step, registration_key: registration,
      })
      if (v?.database !== database || v.registration_key !== registration ||
        !v.steps?.some(row => row.id === step && ['done', 'skipped'].includes(row.state))) {
        throw new Error('Could not confirm this skip. Reload setup.')
      }
      await refresh()
      set({})
    } catch (err) { set({ ...state, error: err.message, busy: false }) }
  }
  async function next() {
    await refresh()
    set({})
  }
  return { ...state, change, skip, next }
}

function Guide({ view, user, refresh, onChanged, always }) {
  const db = view.database
  const s = useStepProgress(db, view.registration_key, refresh)
  const open = s.i ?? (view.next ? view.next.step - 1 : null)
  const step = view.steps[open]
  const [waiting, setWaiting] = useState(false)
  if (!always && !step) return null
  function connected() {
    setWaiting(true)
    onChanged?.()
  }
  return <section className="space-y-3 p-4 rounded border max-w-4xl text-sm"
    data-testid="setup-wizard" aria-label="Set up pg_sage">
    <h2 className="text-lg font-semibold">Set up pg_sage{db ? ' for ' + db : ''}</h2>
    <p role="status">{view.done} of 5 complete. Skipping a step leaves it unfinished.</p>
    <StepList steps={view.steps} db={db} busy={s.busy} open={open} change={s.change} />
    {s.error && <p role="alert">{s.error}</p>}
    {waiting && !db ? <p role="status">Preparing the database.{' '}
      <a className="underline" href="#/manage-databases">See progress</a></p> :
      step ? <div className="space-y-3" key={step.id}>
        <h3 className="font-semibold">{step.title}</h3>
        <Body step={step.id} done={step.state === 'done'} user={user} db={db}
          refresh={s.next} onChanged={onChanged} registered={connected} />
        {step.id === 'backup' && <button type="button" className="underline min-h-11"
          onClick={s.next}>I saved my answer, continue</button>}
        {step.state === 'done' && !['connect', 'backup', 'reach'].includes(step.id) &&
          <button type="button" className="underline min-h-11" onClick={s.next}>Next</button>}
        {db && step.state === 'todo' && reasons[step.id] && <>
          <p>{reasons[step.id]}</p>
          <button type="button" disabled={s.busy} onClick={() => s.skip(step.id)}
            className="underline min-h-11">Skip for now</button>
        </>}
      </div> : <a className="underline" href="#/">Return to Inbox</a>}
    {db && <p>Good to know · Database checks work without AI.{' '}
      <a className="underline" href="#/settings?section=ai">Optional AI setup</a></p>}
  </section>
}

export function GuidedSetup({ database, user, onChanged, always }) {
  const query = useAPI('/api/v1/setup' +
    (database ? '?database=' + encodeURIComponent(database) : ''), 0)
  const v = query.data
  if (query.loading && !v) return <p role="status">Reading setup…</p>
  const expected = ['connect', 'access', 'backup', 'permission', 'reach']
  if (query.error || v?.database !== (database || null) || v.of !== 5 ||
    v.steps?.length !== 5 || !expected.every((id, i) => v.steps[i]?.id === id) ||
    (database && !v.registration_key)) {
    return <p role="alert">Could not confirm setup. {query.error}{' '}
      <button type="button" onClick={() => query.refetch()} className="underline">Try again</button>
    </p>
  }
  return <Guide view={v} user={user} key={v.registration_key || 'new'} always={always}
    refresh={query.refetch} onChanged={onChanged} />
}
