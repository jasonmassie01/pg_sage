import { queryDetailHref } from '../../lib/workload'

// QueryIDLink is a query id that opens its Workload query page (history,
// plan and related issues) in the given database. The id is kept as exact
// text; one that is not a signed integer stays plain text.
export function QueryIDLink({ id, database }) {
  const href = queryDetailHref(id, database)
  const label = <code>{String(id ?? '')}</code>
  if (!href) return label
  return <a className="underline" style={{ color: 'var(--accent)' }} href={href}>{label}</a>
}

// QueryIDLinks is a comma-separated list of QueryIDLink.
export function QueryIDLinks({ ids, database }) {
  return ids.map((id, i) => <span key={id}>{i > 0 && ', '}
    <QueryIDLink id={id} database={database} /></span>)
}
