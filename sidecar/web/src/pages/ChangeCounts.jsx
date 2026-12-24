const rows = [
  ['done', 'Changes made'],
  ['helped', 'Helped'],
  ['no_clear_effect', 'No clear effect'],
  ['undone', 'Undone'],
  ['by_person', 'A person approved'],
  ['by_pg_sage', 'pg_sage started'],
]

export function ChangeCounts({ counts, partial = false }) {
  if (!counts?.total) return <p>Change counts are unavailable.</p>
  if (!counts.total.done && !partial) return <p>No changes yet.</p>
  return <section aria-label="Change results" className="space-y-2 overflow-x-auto">
    <h2 className="font-semibold">What changed</h2>
    <table className="w-full text-right text-sm tabular-nums">
      <thead><tr><th scope="col" className="text-left">Result</th>
        <th scope="col">This week</th><th scope="col">This month</th>
        <th scope="col">All time</th></tr></thead>
      <tbody>{rows.map(([key, label]) => <tr key={key}>
        <th scope="row" className="py-1 text-left font-normal">{label}</th>
        {['this_week', 'this_month', 'total'].map(period => <td key={period}>
          {counts[period]?.[key]?.toLocaleString('en-US') ?? '—'}
        </td>)}
      </tr>)}</tbody>
    </table>
    <p className="text-xs" style={{ color: 'var(--text-secondary)' }}>
      Only measured improvements count as helped. Changes awaiting evidence still count as made.
      Undone changes leave the helped count. Periods start at midnight UTC.
    </p>
  </section>
}
