export function PlanReceipt({ result }) {
  const { store_error, brief_id: id, stored, stored_at: when } = result
  if (store_error) return <p role="status">
    Could not confirm whether this report was saved. Results are shown below.
  </p>
  if (!Number.isSafeInteger(id) || id <= 0 || typeof stored !== 'boolean' ||
      typeof when !== 'string' || !(Date.parse(when) > 0)) return null
  return <p className="text-[var(--text-secondary)]">
    {stored ? 'Saved as' : 'Reused'} revision {id}.
  </p>
}

// Quoted PostgreSQL names can differ only in the number of spaces.
const literal = { whiteSpace: 'pre-wrap' }

function Setting({ row }) {
  return <li className="border-t border-[var(--border)] pt-3 space-y-1">
    <p className="font-medium">
      <span className="capitalize">{row.source}</span> ·{' '}
      <bdi className="font-mono" style={literal}>{row.object}</bdi>
    </p>
    <p>
      <code className="text-[var(--accent)]">{row.name}</code>
      {row.setting !== '' && <> = <code style={literal}>{row.setting}</code></>}
    </p>
    <p>{row.change}</p>
  </li>
}

export function UpgradeSettings({ check }) {
  if (!check) return null
  const { reason, status, rows, total, incomplete } = check
  if (status === 'pass') return <p>{reason}</p>
  const partial = incomplete || status === 'unknown'
  const count = rows?.length ?? 0
  return <div className="rounded border p-4 space-y-3 [overflow-wrap:anywhere]">
    <h3 className="font-semibold">Settings to review</h3>
    {partial && <p className="text-[var(--yellow)]">The settings check is incomplete.</p>}
    {/* The blocker section already explains a failed restore check, including gaps. */}
    {status !== 'block' && <p>{reason}</p>}
    {total > count && <p>Showing {count} of {total} findings. Check all sources before moving.</p>}
    {count > 0 && <ul className="space-y-3">
      {rows.map((row, i) => <Setting key={i} row={row} />)}
    </ul>}
  </div>
}

function tableRisk({ replica_identity: mode, cause }) {
  if (mode === 'full') return 'FULL · ' + cause
  if (mode === 'nothing') return 'NOTHING · Row identity disabled'
  return 'DEFAULT · No primary key'
}

export function UpgradeTables({ check }) {
  if (!check) return null
  const { reason, status, rows, total, incomplete } = check
  if (status === 'pass') return <p>{reason}</p>
  const count = rows?.length ?? 0
  return <div className="rounded border p-4 space-y-3 [overflow-wrap:anywhere]">
    <h3 className="font-semibold">
      {status === 'warn' ? 'Replication warning'
        : status === 'block' ? 'Tables blocking this plan' : 'Tables to check'}
    </h3>
    {(incomplete || status === 'unknown') &&
      <p className="text-[var(--yellow)]">The table check is incomplete.</p>}
    {status !== 'block' && <p>{reason}</p>}
    {total > count && <p>Showing {count} of {total} tables. Check the rest before copying.</p>}
    {count > 0 && <ul className="space-y-2">
      {rows.map(row => <li key={row.table} className="border-t border-[var(--border)] pt-2">
        <bdi className="font-mono" style={literal}>{row.table}</bdi>
        {' · '}{tableRisk(row)}
      </li>)}
    </ul>}
  </div>
}
