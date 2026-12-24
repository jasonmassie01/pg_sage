import { planHref } from './plans'

// PlansWaiting lists the plans and plan stages waiting on a person, from the
// Inbox's own plan source, so Waiting on you counts what the Inbox counts.
// A stage item's id is "<plan>/<ordinal>"; each links to its plan.
export function PlansWaiting({ items }) {
  if (!items.length) return null
  return <section data-testid="pending-plans" className="rounded border p-3 text-sm space-y-1"
    style={{ borderColor: 'var(--border)', background: 'var(--bg-card)' }}>
    <p className="font-medium">Plans waiting on you · {items.length}</p>
    <ul className="space-y-1">
      {items.map(item => {
        const plan = String(item.id).split('/')[0]
        return <li key={`${item.database}/${item.id}`}>
          <a href={planHref(plan, item.database)} className="underline"
            style={{ color: 'var(--accent)' }}>{item.title || `Plan ${plan}`}</a>
          <span style={{ color: 'var(--text-secondary)' }}> · {item.database} · {item.why}</span>
        </li>
      })}
    </ul>
  </section>
}
