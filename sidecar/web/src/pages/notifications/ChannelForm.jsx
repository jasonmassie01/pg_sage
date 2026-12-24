// Create or edit a notification channel (alerting-10). Without a channel
// it creates one; with one it edits it: the type is fixed, and secrets
// hold the API's masked values, sent back unchanged so the store keeps
// the originals. The API's validation message is shown as it comes.
import { useState } from 'react'
import { inputStyle, FormField, StatusMessages } from './shared'
import { ChannelScope } from './ChannelScope'
import { ChannelFields } from './ChannelFields'
import {
  CHANNELS_URL, CHANNEL_TYPES, clientError, defaultConfig, failureMessage, payloadConfig,
} from './channelConfig'

class TestFailed extends Error {}

async function saveChannel(channel, name, type, config, options) {
  const editing = Boolean(channel)
  const res = await fetch(editing ? `${CHANNELS_URL}/${channel.id}` : CHANNELS_URL, {
    method: editing ? 'PUT' : 'POST',
    headers: { 'Content-Type': 'application/json' },
    credentials: 'include',
    body: JSON.stringify(editing
      ? { name, config, enabled: channel.enabled, ...options }
      : { name, type, config, ...options }),
  })
  if (res.status === 502 && options.test_before_save) {
    const body = await res.json()
    if (body?.code === 'test_failed') throw new TestFailed(body.error)
    throw new Error('Save unconfirmed. Check the channel list before trying again.')
  }
  if (!res.ok) throw new Error(await failureMessage(res, 'Failed to save channel'))
  if (editing) return { id: channel.id }
  const data = await res.json()
  if (!Number.isSafeInteger(data?.id) || data.id < 1) {
    throw new Error('Save unconfirmed. Check the channel list before trying again.')
  }
  return data
}

function NameInput({ prefix, name, onChange }) {
  return (
    <FormField label="Name">
      <input value={name} required aria-label="Name" data-testid={`${prefix}-name`}
        onChange={e => onChange(e.target.value)}
        className="px-3 py-1.5 rounded text-sm" style={inputStyle} />
    </FormField>
  )
}

function TypeSelect({ prefix, type, disabled, onChange }) {
  return (
    <FormField label="Type">
      <select value={type} disabled={disabled} aria-label="Type"
        data-testid={`${prefix}-type`}
        onChange={e => onChange(e.target.value)}
        className="px-3 py-1.5 rounded text-sm" style={inputStyle}>
        {CHANNEL_TYPES.map(([value, label]) => (
          <option key={value} value={value}>{label}</option>
        ))}
      </select>
    </FormField>
  )
}

function FormButtons({ prefix, saving, editing, onCancel, test, retry }) {
  return (
    <div className="flex gap-2">
      <button type="submit" disabled={saving} data-testid={`${prefix}-submit`}
        className="px-4 py-1.5 rounded text-sm font-medium"
        style={{ background: 'var(--accent-solid)', color: '#fff' }}>
        {saving ? 'Saving...' : editing ? 'Save' : test ? 'Send test and save' : 'Add Channel'}
      </button>
      {retry && <button type="submit" disabled={saving} name="skipTest" value="yes"
        className="underline px-2 text-sm">Save anyway</button>}
      {onCancel && (
        <button type="button" onClick={onCancel} data-testid={`${prefix}-cancel`}
          className="px-4 py-1.5 rounded text-sm" style={{ color: 'var(--text-secondary)' }}>
          Cancel
        </button>
      )}
    </div>
  )
}

export function ChannelForm({ channel = null, onSaved, onCancel, databases }) {
  const editing = Boolean(channel)
  const [scope, setScope] = useState(channel?.databases || [])
  const [failed, setFailed] = useState(false)
  const prefix = editing ? 'edit-channel' : 'add-channel'
  const [name, setName] = useState(channel?.name ?? '')
  const [type, setType] = useState(channel?.type ?? 'slack')
  const supports = Array.isArray(databases) && type !== 'jira'
  const test = supports && !editing
  const [config, setConfig] = useState(() => ({ ...(channel?.config ?? defaultConfig('slack')) }))
  const [saving, setSaving] = useState(false)
  const [error, setError] = useState(null)

  function changeType(next) {
    setType(next)
    setConfig(defaultConfig(next))
  }

  async function handleSubmit(e) {
    e.preventDefault()
    if (saving || supports && scope === null) return
    setError(null)
    const blocked = clientError(type, config)
    if (blocked) {
      setError(blocked)
      return
    }
    const sent = payloadConfig(type, config, editing)
    setSaving(true)
    try {
      const options = supports ? { databases: scope } : {}
      const skip = failed && e.nativeEvent.submitter?.name === 'skipTest'
      if (test) options.test_before_save = !skip
      const receipt = await saveChannel(channel, name, type, sent, options)
      if (!editing) {
        setName('')
        setScope([])
        setFailed(false)
        changeType('slack')
      }
      const saved = { id: receipt.id, name, type, config: sent }
      if (test && receipt.test_sent === true) saved.testSent = true
      onSaved(saved)
    } catch (err) {
      setFailed(err instanceof TestFailed)
      setError(err.message)
    } finally {
      setSaving(false)
    }
  }

  return (
    <form onSubmit={handleSubmit} onChange={() => setFailed(false)} className="flex flex-col gap-3">
      <fieldset className="contents" disabled={saving}>
      <StatusMessages error={error} />
      <div className="flex gap-3 flex-wrap items-end">
        <NameInput prefix={prefix} name={name} onChange={setName} />
        <TypeSelect prefix={prefix} type={type} disabled={editing} onChange={changeType} />
      </div>
      <ChannelFields prefix={prefix} type={type} config={config} setConfig={setConfig} />
      {supports && <ChannelScope
        available={databases} chosen={scope} onChange={setScope} />}
      <FormButtons prefix={prefix} saving={saving} editing={editing} onCancel={onCancel}
        test={test} retry={failed} />
      </fieldset>
    </form>
  )
}
