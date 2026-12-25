import { IssueSessionReviews } from '../../components/setup/SessionReviews'
import { CaseActivity } from './CaseActivity'
import { CopyRetirement } from './CopyRetirement'
import { useAPI } from '../../hooks/useAPI'
import { QueryState } from '../../components/QueryState'
import { CopyHandoff } from '../../components/CopyHandoff'
import { formatTime } from '../../lib/time'
import { aliasProblem } from '../databases/databaseAlias'

export function IssueReader({ database, id, user }) {
  if (!id || aliasProblem(database)) {
    return <p role="alert">Choose one database and open an issue from its list.</p>
  }
  return <ReadOne user={user} database={database} id={id}
    key={JSON.stringify([database, id])} />
}

function ReadOne({ database, id, user }) {
  const query = useAPI('/api/v1/issue?' + new URLSearchParams({ database, id }), 30000)
  return <QueryState query={query}>
    {data => {
      const item = data?.card
      const details = data?.details
      if (item?.id !== id || item.database !== database ||
        details?.id !== id || details.database_name !== database) {
        return <p role="alert">The issue does not match this link. Open the list and try again.</p>
      }
      return <IssueSummary user={query.error || query.stale ? null : user}
        item={item} details={details} text={data.agent_text} />
    }}
  </QueryState>
}

function IssueSummary({ item, details, text, user }) {
  const target = new URLSearchParams({ database: item.database, case: item.id })
  const list = new URLSearchParams({ database: item.database, view: 'priorities' })
  return <section className="space-y-4 max-w-3xl">
    <a href={'#/issues?' + list} className="underline">Back to issues on {item.database}</a>
    <h2 className="text-xl font-semibold">{item.title}</h2>
    {item.object && <p className="name font-mono">{item.object}</p>}
    {details.observed_at && <p>Last seen {formatTime(details.observed_at)}</p>}
    <div className="rounded border p-4 space-y-2" style={{ borderColor: 'var(--border)' }}>
      <h3 className="font-semibold">Why it matters</h3>
      <p>{item.effect}</p>
      {item.sure && <p>{item.sure}</p>}
      <h3 className="font-semibold">What to do</h3>
      <p>{item.todo}</p>
      {item.names && <p className="name">{item.names}</p>}
      {item.undo && <p>{item.undo}</p>}
    </div>
    <IssueSessionReviews user={user} issue={details} />
    <CaseActivity caseRow={details} focused standalone
      canReview={user?.role === 'admin' || user?.role === 'operator'} />
    <CopyRetirement details={details} admin={user?.role === 'admin'} />
    <div className="sage-issue-buttons flex gap-4 flex-wrap items-center">
      {item.id.startsWith('finding:' + item.database + ':old_version:') &&
        <a className="underline" href={'#/advanced/upgrade?database='
          + encodeURIComponent(item.database)}>Show the steps</a>}
      <a href={'#/issues?' + target} className="underline">Open evidence and investigation</a>
      <a href={'#/changes?' + target} className="underline">Review changes</a>
      <CopyHandoff text={text} label="Copy for a teammate" />
    </div>
  </section>
}
