import { aliasProblem } from '../pages/databases/databaseAlias'
import { splitRoute } from '../routes'

export const checkup = '/advanced/checkup'

// The normal picker intentionally chooses a sole database on first visit.
// A named link must never borrow it for a read receipt or a decision.
export function databaseLinkIssue(route, fleet, selected) {
  const { path, query } = splitRoute(route)
  const params = new URLSearchParams(query)
  const issueLink = path === '/issues' && params.has('id')
  const changeLink = ['/changes', '/agents'].includes(path) &&
    (params.has('database') || params.has('db'))
  const scoped = ['/', checkup, '/ledger', '/database', '/autonomy'].includes(path)
  const upgrade = path === '/advanced/upgrade'
  if (!issueLink && !changeLink && !scoped && !upgrade) return null
  if (params.has('db')) return 'invalid' // Only Review accepts and normalizes this shorthand.
  const names = params.getAll('database')
  // A missing remembered choice must not send a plan to a different sole member.
  if (upgrade && !names.length && selected && selected !== 'all') names.push(selected)
  const [db] = names
  const review = path === checkup
  // Inbox has its own startup delay and read-only fallback on an inventory outage.
  if (!names.length && (path === '/' || !selected || selected === 'all')) return null
  if (review && db && !fleet.data) return null // Review shows the initial inventory error.
  if (fleet.error || fleet.stale) return 'offline'
  if (fleet.loading || !fleet.data) return 'loading'
  if (!names.length) return null
  // Review rejects invalid record pins with its own explanation.
  if (review && params.has('run') && !db) return null
  if (names.length !== 1 || aliasProblem(db)) return 'invalid'
  const rows = fleet.data.databases
  if (rows === null) return 'missing'
  if (!Array.isArray(rows) || rows.some(row => typeof row?.name !== 'string' || !row.name)) {
    return 'offline'
  }
  if (rows.filter(row => row.name === db).length === 1) return null
  return review && params.has('run') ? 'pin' : 'missing'
}
