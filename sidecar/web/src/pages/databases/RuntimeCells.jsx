import {
  DASH, budgetState, connectionLabel, findingsLabel, haLabel, healthLabel,
  healthReasons, stopLabel, trustState,
} from './runtimeStatus'

import { aliasProblem } from './databaseAlias'
import './fleet-table.css'
import './fleet-grid.css'

const CONNECTION_CLASS = {
  connected: 'fleet-good',
  disconnected: 'fleet-error',
  'not running': 'fleet-warning',
}

// RuntimeCells renders one database's runtime state as table cells, the
// same on managed and read-only fleet rows (fleet-06). runtime is the
// GET /api/v1/databases row, or undefined when there is none; runtimeKnown
// says whether that inventory was read; registeredTrust, when given, is
// the registered trust level an effective level can override.
export function RuntimeCells({
  runtime, runtimeKnown = true, registeredTrust, onSelectDatabase, registration,
}) {
  const status = runtime?.status || {}
  const connection = connectionLabel(runtime, runtimeKnown, registration)
  const ha = runtime ? haLabel(status) : ''
  const reasons = healthReasons(status)
  const trust = trustState(status, registeredTrust)
  const budget = budgetState(runtime)
  const tone = CONNECTION_CLASS[connection] || 'fleet-secondary'
  return (
    <>
      <td data-testid="runtime-connection" className={`fleet-status ${tone}`}>
        {connection}
        {ha && <span className="fleet-secondary text-xs">· {ha}</span>}
      </td>
      <td className={status.findings_critical > 0 ? 'fleet-issues fleet-error' : 'fleet-issues'}
        data-testid="runtime-findings">
        {runtime ? findingsLabel(status) : DASH}
      </td>
      <td className="fleet-health" data-testid="runtime-health">
        {runtime ? healthLabel(status) : DASH}
        {reasons.length > 0 && (
          <span className="fleet-secondary block font-sans text-xs">{reasons.join('; ')}</span>
        )}
      </td>
      <td className="fleet-effective fleet-secondary" data-testid="runtime-trust">
        {runtime ? trust.effective : DASH}
        {runtime && trust.override && (
          <span data-testid="runtime-trust-override" className="fleet-warning ml-1 text-xs"
            title={`registered as ${registeredTrust}`}>override</span>
        )}
      </td>
      <td data-testid="runtime-stop"
        className={runtime?.emergency_stopped
          ? 'fleet-stop fleet-error' : 'fleet-stop fleet-secondary'}>
        {stopLabel(runtime)}
      </td>
      <td className={budget.exhausted ? 'fleet-budget fleet-error' : 'fleet-budget'}
        data-testid="runtime-budget">
        {budget.label}{budget.exhausted ? ' · exhausted' : ''}
      </td>
      <td className="fleet-explore">
        {runtimeKnown && !aliasProblem(runtime?.name)
          ? <InspectLink database={runtime.name} select={onSelectDatabase} /> : DASH}
      </td>
    </>
  )
}

function InspectLink({ database, select }) {
  function inspect(event) {
    // Opening another tab or copying a link must leave this tab's selection intact.
    if (event.defaultPrevented || event.button !== 0 || event.ctrlKey || event.metaKey ||
        event.shiftKey || event.altKey) return
    select?.(database)
  }
  return <a href={'#/database?database=' + encodeURIComponent(database)}
    data-testid="runtime-inspect" onClick={inspect}
    className="fleet-link underline">
    Inspect database</a>
}
