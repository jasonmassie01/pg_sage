// UNRESOLVED is what an approval whose result is ambiguous did: the reply
// was lost (it may have run) or it ran without its result being recorded.
const UNRESOLVED = {
  indeterminate: 'Approved, but the outcome is unknown: the change may have run. '
    + 'Inspect the execution attempt before any retry.',
  executed_but_unrecorded: 'Approved; the change ran, but its result was not recorded. '
    + 'Reconcile the execution attempt before any retry.',
}

function followChange(body) {
  const { id, queue_id, database, status, execution_started, ok, executed } = body
  if (!Number.isSafeInteger(id) || id < 1 || queue_id !== id ||
      typeof database !== 'string' || !database.trim() ||
      status !== 'executing' || execution_started !== true || ok !== true ||
      (executed != null && executed !== false) || body.error) {
    return { ok: false, text: 'The decision is unconfirmed. Check In progress and History ' +
      'in Changes before trying again.' }
  }
  return { ok: true, text: `Change #${id} on ${database} started. ` +
    'Follow it in Changes under In progress, then History. The result is still pending.' }
}

// approvalOutcomeMessage turns an approve response into a truthful
// message: executed, approved but not run, an unknown outcome, or refused
// (and why). A scheduled approval names where it is cancelled: the
// "Approved, waiting for the maintenance window" list inside Waiting on
// you (ux-05a win 4).
export function approvalOutcomeMessage(status, json) {
  const body = json || {}
  const ok = status >= 200 && status < 300
  if (Object.hasOwn(UNRESOLVED, body.status || '')) {
    return { ok: false, text: UNRESOLVED[body.status] }
  }
  const refused = status === 409 && body.code === 'content_changed'
  const reason = typeof body.error === 'string' ? body.error.trim() : ''
  if (reason && (refused || body.code === 'changed_meanwhile')) {
    return { ok: false, text: reason }
  }
  if (status === 202) return followChange(body)
  if (ok && body.status === 'scheduled') {
    return { ok: true, text: 'Approved. Scheduled for the window opening ' +
      (body.run_after_label || 'of the next maintenance window') +
      '; pg_sage checks the policy again then. Cancel it under Waiting on you > ' +
      'Approved, waiting for the maintenance window.' }
  }
  if (ok && body.executed) {
    return { ok: true, text: 'Approved and executed; verification: ' +
      (body.verification_status || 'pending') }
  }
  if (ok && (body.execution_started === true || body.status === 'executing')) {
    return { ok: true, text: 'Approval accepted; execution started. '
      + 'Completion and outcome verification are still pending.' }
  }
  if (ok && body.ok === true && body.executed == null) {
    return { ok: true, text: 'Approval accepted. Execution has not been confirmed; '
      + 'check In progress and History for the recorded result.' }
  }
  if (ok) {
    return { ok: false, text: 'The action did not run: ' +
      (body.error || 'execution was not confirmed') }
  }
  if (refused) {
    return { ok: false, text: 'This action changed after this card was shown. ' +
      'Reload and review it again.' }
  }
  return { ok: false, text: body.error || `Approve failed (${status})` }
}

// allowAlwaysOutcomeMessage reads an approve-and-allow response (ux-07a):
// the action's outcome, then whether the class now runs unattended. An
// approval whose promotion was refused says so; it is still approved.
export function allowAlwaysOutcomeMessage(status, json) {
  const body = json || {}
  const action = approvalOutcomeMessage(status, body)
  if (!action.ok) return action
  const summary = action.text.replace(/\.$/, '')
  if (body.allow_always) {
    return { ok: true, text: `${summary}. It now runs unattended `
      + `(${body.autonomy_level || 'L3'}); pg_sage stops asking.` }
  }
  return { ok: false, text: `${summary}. `
    + (body.autonomy_error || 'approved; autonomy unchanged') }
}
