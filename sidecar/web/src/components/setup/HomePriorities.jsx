import { SessionReviews } from './SessionReviews'
import { useAPI } from '../../hooks/useAPI'
import { formatTime } from '../../lib/time'
import { aliasProblem } from '../../pages/databases/databaseAlias'

const when = new Map([['now', 'Act now'], ['plan', 'Plan'], ['tidy', 'Tidy up'], ['', 'Note']])

function validPage(data, database, databases) {
  if (!Array.isArray(data?.cards) || data.cards.length > 4 ||
    !Number.isSafeInteger(data.total_issues) || data.total_issues < data.cards.length ||
    (data.total_issues && !data.cards.length)) return false
  const allowed = new Set(databases.map(row => row?.name))
  return data.cards.every(row => row && typeof row.id === 'string' && row.id &&
    typeof row.title === 'string' && row.title && allowed.has(row.database) &&
    (database === 'all' || row.database === database) && !aliasProblem(row.database) &&
    when.has(row.urgency))
}

function usePriorities({ fleet, database, explicitSetup, user }) {
  const databases = fleet?.data?.home?.databases
  const ready = !fleet?.error && !fleet?.stale && !explicitSetup && Array.isArray(databases) &&
    databases.length && (database === 'all' || databases.some(db => db.name === database))
  const scope = database === 'all' ? '' : '?database=' + encodeURIComponent(database)
  const query = useAPI(ready ? '/api/v1/home' + scope : null, 30000)
  if (!ready) return {}
  const page = query.data
  const uncertain = query.loading || query.error || query.stale || page?.incomplete ||
    !validPage(page, database, databases)
  const immediate = uncertain || page.session_reviews?.length > 0 ||
    page.cards.some(item => item.urgency === 'now')
  return {
    blockQuiet: immediate || page.state !== 'watching' || page.cards.length > 0,
    // Keep the session review mounted across refreshes so its receipt survives
    // when the blocker clears and only routine cards remain.
    priorities: <HomePriorities query={query} database={database} databases={databases}
      user={user} deferCards={!immediate} />,
    routine: !immediate && <PriorityList data={page} database={database} />,
  }
}

export function PrioritizedHome({ children, ...props }) {
  const { priorities, blockQuiet, routine } = usePriorities(props)
  return <>
    {priorities}
    {children(blockQuiet, routine)}
  </>
}

function Priority({ item }) {
  const link = '#/issue?' + new URLSearchParams({ database: item.database, id: item.id })
  return <li className="min-w-0 border-l-4 py-1 px-3 [overflow-wrap:anywhere]"
    style={{ borderColor: item.urgency === 'now' ? 'var(--red)' : 'var(--border)' }}>
    <p className="text-xs">
      {when.get(item.urgency)}{item.horizon && ' ' + item.horizon}
      {item.by && ' by ' + formatTime(item.by)} · <bdi>{item.database}</bdi>
    </p>
    <a className="font-semibold underline underline-offset-2 block py-1"
      href={link}>{item.title}</a>
    {item.effect && <p className="text-sm">{item.effect}</p>}
    {item.names && <p className="text-sm">{item.names}</p>}
  </li>
}

export function HomePriorities({ query, database, databases, user, deferCards }) {
  if (query.loading && !query.data) return <p role="status">Checking open issues…</p>
  const { data } = query
  if (query.error || query.stale || !validPage(data, database, databases)) {
    return <p role="alert">
      Could not confirm which issues need attention.{' '}
      <button type="button" className="underline" onClick={() => query.refetch()}>Retry</button>
    </p>
  }
  return <>
    <SessionReviews user={user} query={query} database={database} databases={databases} />
    {!deferCards && <PriorityList data={data} database={database} />}
  </>
}

function PriorityList({ data, database }) {
  const more = data.total_issues - data.cards.length
  const scope = database === 'all' ? '' : '&database=' + encodeURIComponent(database)
  return <>
    {!!data.cards.length && <section aria-label="Priority issues" className="space-y-2">
      <ul className="grid lg:grid-cols-2 gap-3">
        {data.cards.map(item => <Priority key={JSON.stringify([item.database, item.id])}
          item={item} />)}
      </ul>
      {more > 0 && <a className="inline-flex min-h-11 items-center underline"
        href={'#/issues?view=priorities' + scope}>{more} more {more === 1 ? 'issue' : 'issues'}</a>}
    </section>}
    {data.incomplete && <p role="status">The issue list is incomplete. Some checks are missing.</p>}
  </>
}
