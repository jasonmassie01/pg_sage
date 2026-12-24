import { useAPI } from '../../hooks/useAPI'
import { ErrorBanner } from '../../components/ErrorBanner'
import { cardStyle, DELIVERY_STATUS_COLORS as STATUS_COLORS } from './shared'
import { formatTime } from '../../lib/time'

// logURL is the log read for the selected database; the fleet-wide
// scope ('all') or none lists every database (alerting-06c).
function logURL(database) {
  const params = new URLSearchParams({ limit: '100' })
  if (database && database !== 'all') params.set('database', database)
  return `/api/v1/notifications/log?${params.toString()}`
}

export function LogTab({ database } = {}) {
  const query = useAPI(logURL(database), 30000)
  const entries = Array.isArray(query.data?.log) ? query.data.log : []
  const error = query.error?.startsWith('Request failed (')
    ? `Failed to load log (${query.errorStatus})`
    : query.error && 'Failed to load log: ' + query.error
  if (query.loading) return <p role="status">Loading notifications…</p>
  return (
    <div>
      {error && <div className="mb-4"><ErrorBanner message={error} /></div>}
      {!entries.length ? (error ? null : (
        <div className="text-sm p-4"
          style={{ color: 'var(--text-secondary)' }}>
          No notifications sent yet.
        </div>
      )) : (
        <div className="rounded-lg overflow-hidden"
          style={cardStyle}>
          <table className="sage-responsive w-full text-sm">
            <thead>
              <tr style={{
                borderBottom: '1px solid var(--border)',
              }}>
                {['Event', 'Database', 'Subject', 'Status', 'Error',
                  'Sent'].map(h => (
                  <th scope="col" key={h}
                    className="text-left px-4 py-2 text-xs"
                    style={{
                      color: 'var(--text-secondary)',
                    }}>
                    {h}
                  </th>
                ))}
              </tr>
            </thead>
            <tbody>
              {entries.map(e => (
                <tr key={e.id} style={{
                  borderBottom: '1px solid var(--border)',
                }}>
                  <td data-label="Event" className="px-4 py-2"
                    style={{
                      color: 'var(--text-primary)',
                    }}>
                    {e.event}
                  </td>
                  <td data-label="Database" className="px-4 py-2 text-xs"
                    data-testid={`notify-database-${e.id}`}
                    style={{ color: 'var(--text-secondary)' }}>
                    {e.database || 'unknown'}
                  </td>
                  <td data-label="Subject" className="px-4 py-2"
                    style={{
                      color: 'var(--text-primary)',
                    }}>
                    {e.subject}
                  </td>
                  <td data-label="Status" className="px-4 py-2">
                    <span data-testid={`notify-status-${e.id}`} style={{
                      color: STATUS_COLORS[e.status]
                        || 'var(--text-secondary)',
                    }}>
                      {e.status}
                    </span>
                  </td>
                  <td data-label="Error" className="px-4 py-2 text-xs"
                    data-testid={`notify-error-${e.id}`}
                    style={{
                      color: 'var(--text-secondary)',
                    }}>
                    {e.error || '-'}
                  </td>
                  <td data-label="Sent" className="px-4 py-2 text-xs"
                    style={{
                      color: 'var(--text-secondary)',
                    }}>
                    {formatTime(e.sent_at)}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </div>
  )
}
