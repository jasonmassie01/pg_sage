const labels = {
  default: 'DEFAULT · No usable primary key',
  nothing: 'NOTHING · Row identity disabled',
  'missing index': 'Missing index for the selected replica identity',
  'deferrable primary key': 'Deferrable primary key · Cannot identify the row immediately',
}

function TableRisk({ row }) {
  const mode = row.replica_identity
  return <li className="break-words">
    <bdi className="font-mono [overflow-wrap:anywhere]" style={{ whiteSpace: 'pre-wrap' }}>
      {row.table}
    </bdi>
    {' · '}{mode === 'full' ? 'FULL · ' + row.cause : labels[mode]}
  </li>
}

export function UpgradePublisher({ check }) {
  if (!check) return null
  if (check.status === 'pass') return <p>{check.reason}</p>
  const rows = check.rows ?? []
  return <section className="space-y-2">
    <h4 className="font-semibold">
      {check.status === 'warn' ? 'Publisher writes to review'
        : check.status === 'block' ? 'Tables blocking this plan' : 'Publisher checks incomplete'}
    </h4>
    {check.incomplete && check.status !== 'unknown' && <p>The table check is incomplete.</p>}
    {check.status !== 'block' && <p>{check.reason}</p>}
    {rows.length < check.total &&
      <p>Showing {rows.length} of {check.total} tables. Check the rest before cutover.</p>}
    {rows.length > 0 && <ul className="space-y-2">
      {rows.map(row => <TableRisk key={row.table} row={row} />)}
    </ul>}
  </section>
}
