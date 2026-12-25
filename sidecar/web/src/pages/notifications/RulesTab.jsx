import { useState } from 'react'
import { useConfirm } from '../../hooks/useConfirm'
import { useAPI } from '../../hooks/useAPI'
import { apiSend } from '../../lib/api'
import { QueryState } from '../../components/QueryState'
import { combineQueries } from '../../lib/queryState'
import {
  inputStyle, cardStyle, EVENT_TYPES, SEVERITIES, defaultMinSeverity,
  FormField, ConfigBadge, CONFIG_MANAGED_TITLE, isConfigManaged,
} from './shared'
import { ErrorBanner } from '../../components/ErrorBanner'

const rulesURL = '/api/v1/notifications/rules'
const events = {
  action_executed: 'A change ran', action_failed: 'A change failed',
  approval_needed: 'Approval is needed', finding_critical: 'An urgent issue',
  finding_opened: 'A new issue', finding_resolved: 'An issue closed',
  query_rewrite_suggested: 'A query could be rewritten',
  incident_detected: 'Trouble started', incident_escalated: 'Trouble got worse',
  incident_resolved: 'Trouble ended', custodian_escalation: 'Maintenance needs help',
  fact_expired: 'A saved fact expired', canary_interrupted: 'A trial was interrupted',
  digest_ready: 'Summary ready',
}
const messages = { info: 'Everything', warning: 'Warnings and up', critical: 'Critical only' }

export function RulesTab() {
  const rules = useAPI(rulesURL, 0)
  const channels = useAPI('/api/v1/notifications/channels', 0)
  const query = combineQueries([rules, channels], () => {
    rules.refetch()
    channels.refetch()
  })
  const valid = Array.isArray(rules.data?.rules) && Array.isArray(channels.data?.channels)
  return <QueryState query={query}>
    {valid && !query.error
      ? <RuleEditor rules={rules.data.rules} fetchRules={rules.refetch}
        channels={channels.data.channels.filter(ch => ch.type !== 'jira')} />
      : !query.error && <ErrorBanner message="The rules or channels list is incomplete."
        onRetry={query.refetch} />}
  </QueryState>
}

function RuleEditor({ rules, channels, fetchRules }) {
  const { askConfirm, dialog } = useConfirm()
  const [success, setSuccess] = useState('')
  const [error, setError] = useState(null)
  const first = channels.find(ch => !isConfigManaged(ch))
  const [channelId, setChannelId] = useState(first ? String(first.id) : '')
  const [event, setEvent] = useState(EVENT_TYPES[0])
  const [minSeverity, setMinSeverity] = useState(
    defaultMinSeverity(EVENT_TYPES[0]))
  const [creating, setCreating] = useState(false)

  async function write(method, path, body, message) {
    setSuccess('')
    setError(null)
    try {
      await apiSend(method, rulesURL + path, body)
      setSuccess(message)
      await fetchRules()
    } catch (err) {
      setError(err.message)
    }
  }

  async function handleCreate(e) {
    e.preventDefault()
    if (creating || !channelId) return
    setCreating(true)
    await write('POST', '', {
      channel_id: Number(channelId), event, min_severity: minSeverity,
    }, 'Rule added.')
    setCreating(false)
  }

  function handleToggle(rule) {
    return write('PUT', '/' + rule.id, { enabled: !rule.enabled }, 'Rule updated.')
  }

  async function handleDelete(rule) {
    const destination = channelName(rule.channel_id)
    const name = events[rule.event] || rule.event
    const other = rules.some(r => r.id !== rule.id && r.enabled && r.event === rule.event
      && channels.some(ch => ch.id === r.channel_id && ch.enabled))
    const consequence = rule.enabled && !other
      ? 'No other active rule here covers this event. People may miss urgent messages.'
      : 'This rule will no longer send messages.'
    if (!await askConfirm({
      title: `Delete the rule “${name} → ${destination}”?`, action: 'Delete', consequence,
    })) return
    await write('DELETE', '/' + rule.id, undefined, 'Rule deleted.')
  }

  const channelName = (id) => {
    const ch = channels.find(c => c.id === id)
    return ch ? ch.name : `#${id}`
  }

  return (
    <div>
      {dialog}
      {success && <p role="status">{success}</p>}
      {error && <div className="mb-4"><ErrorBanner message={error} /></div>}
      <div className="rounded-lg p-4 mb-6"
        style={cardStyle}>
        <h2 className="text-sm font-semibold mb-3"
          style={{ color: 'var(--text-primary)' }}>
          Add Rule
        </h2>
        <form onSubmit={handleCreate}
          className="flex gap-3 flex-wrap items-end">
          <FormField label="Channel">
            <select value={channelId}
              data-testid="add-rule-channel"
              onChange={e => setChannelId(e.target.value)}
              className="px-3 py-1.5 rounded text-sm"
              style={inputStyle}>
              {channels.filter(ch => !isConfigManaged(ch)).map(ch => (
                <option key={ch.id} value={ch.id}>
                  {ch.name}
                </option>
              ))}
            </select>
          </FormField>
          <FormField label="Event">
            <select value={event}
              data-testid="add-rule-event"
              onChange={e => {
                setEvent(e.target.value)
                setMinSeverity(defaultMinSeverity(e.target.value))
              }}
              className="px-3 py-1.5 rounded text-sm"
              style={inputStyle}>
              {EVENT_TYPES.map(ev => (
                <option key={ev} value={ev}>{events[ev] || ev}</option>
              ))}
            </select>
          </FormField>
          <FormField label="When to send">
            <select value={minSeverity}
              data-testid="add-rule-severity"
              onChange={e => setMinSeverity(e.target.value)}
              className="px-3 py-1.5 rounded text-sm"
              style={inputStyle}>
              {SEVERITIES.map(s => (
                <option key={s} value={s}>{messages[s] || s}</option>
              ))}
            </select>
          </FormField>
          <button type="submit" disabled={creating || !channelId}
            data-testid="add-rule-submit"
            className="px-4 py-1.5 rounded text-sm font-medium"
            style={{
              background: 'var(--accent-solid)', color: '#fff',
            }}>
            {creating ? 'Adding...' : 'Add Rule'}
          </button>
        </form>
      </div>
      <RuleTable rules={rules} channelName={channelName}
        onToggle={handleToggle} onDelete={handleDelete} />
    </div>
  )
}

function RuleTable({
  rules, channelName, onToggle, onDelete,
}) {
  if (!rules.length) {
    return (
      <div className="text-sm p-4"
        style={{ color: 'var(--text-secondary)' }}>
        No rules configured.
      </div>
    )
  }

  return (
    <div className="rounded-lg overflow-hidden"
      style={cardStyle}>
      <table className="sage-responsive w-full text-sm" data-testid="rules-table">
        <thead>
          <tr style={{
            borderBottom: '1px solid var(--border)',
          }}>
            {['Channel', 'Event', 'Min Severity',
              'Enabled', ''].map(h => (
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
          {rules.map(r => (
            <tr key={r.id} data-testid="rule-row" style={{
              borderBottom: '1px solid var(--border)',
            }}>
              <td data-label="Channel" className="px-4 py-2"
                style={{ color: 'var(--text-primary)' }}>
                {channelName(r.channel_id)}
                {isConfigManaged(r) && <ConfigBadge />}
              </td>
              <td data-label="Event" className="px-4 py-2"
                style={{ color: 'var(--text-secondary)' }}>
                {events[r.event] || r.event}
              </td>
              <td data-label="Minimum severity" className="px-4 py-2"
                style={{ color: 'var(--text-secondary)' }}>
                {messages[r.min_severity] || r.min_severity}
              </td>
              <td data-label="Enabled" className="px-4 py-2">
                <button onClick={() => onToggle(r)}
                  aria-label={`Toggle ${events[r.event] || r.event} for ${channelName(r.channel_id)}`}
                  aria-pressed={r.enabled} data-testid="rule-toggle-button"
                  disabled={isConfigManaged(r)}
                  title={isConfigManaged(r) ? CONFIG_MANAGED_TITLE : undefined}
                  className="text-xs px-2 py-1 rounded"
                  style={{
                    color: r.enabled
                      ? '#22c55e' : '#ef4444',
                  }}>
                  {r.enabled ? 'ON' : 'OFF'}
                </button>
              </td>
              <td data-label="Actions" className="px-4 py-2 text-right">
                <button onClick={() => onDelete(r)}
                  aria-label={`Delete ${events[r.event] || r.event} for ${channelName(r.channel_id)}`}
                  data-testid="rule-delete-button"
                  disabled={isConfigManaged(r)}
                  title={isConfigManaged(r) ? CONFIG_MANAGED_TITLE : undefined}
                  className="px-2 py-1 rounded text-xs"
                  style={{ color: '#ef4444' }}>
                  Delete
                </button>
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  )
}
