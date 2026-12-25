import { useAPI } from '../../hooks/useAPI'
import { uncachedGet } from '../../lib/api'
import { askURL } from '../../lib/ask'

export function Questions({ database, busy, onAsk }) {
  const query = useAPI(askURL(database) + '/questions', 0, uncachedGet)
  if (query.error || !Array.isArray(query.data)) return null
  const rows = query.data.filter(q => typeof q?.id === 'string' && typeof q.text === 'string'
    && q.id && q.text.trim())
  if (!rows.length) return null
  return <section className="grid gap-2">
    <h3 className="font-medium">Ask the checks</h3>
    <p className="text-sm">These questions use collected facts. No AI call or token charge.</p>
    <div className="flex flex-wrap gap-2">
      {rows.map(q => <button key={q.id} type="button" disabled={busy}
        className="rounded border px-3 py-2 text-sm text-left disabled:opacity-60"
        onClick={() => onAsk(q.text, q.id)}>{q.text}</button>)}
    </div>
  </section>
}
