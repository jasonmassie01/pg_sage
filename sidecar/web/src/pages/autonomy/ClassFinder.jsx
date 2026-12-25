import { matchingViews } from './firstDay'

export function ClassFinder({ data, views, filter, setFilter, term, setTerm, search, children }) {
  const visible = matchingViews(views, filter, term)
  const count = visible.reduce((sum, view) => sum + view.rows.length, 0)
  function clear() {
    setFilter('all')
    setTerm('')
    search.current?.focus()
  }
  return <>
    <div className="autonomy-search" role="search" aria-label="Explore classes">
      <label>Find a class
        <input type="search" value={term} ref={search} placeholder="Action, reason or database"
          onChange={event => setTerm(event.target.value)} />
      </label>
      <label>Show
        <select value={filter} onChange={event => setFilter(event.target.value)}>
          {data.options.filter(o => o.count > 0 || o.key === filter).map(option =>
            <option key={option.key} value={option.key}>
              {option.title} ({option.count})
            </option>)}
        </select>
      </label>
      <button type="button" onClick={clear} disabled={!term && filter === 'all'}>
        Clear filters
      </button>
    </div>
    <p role="status" aria-live="polite" className="text-sm mb-2">
      {count > 0 ? `Showing ${count} of ${data.counts.all}` : 'No matching classes.'}
      {count > 0 && ' Open a class for the reason and evidence.'}
    </p>
    <div className="space-y-3">{children(visible)}</div>
  </>
}
