import { useEffect, useRef, useState } from 'react'
import { useAPI } from '../../hooks/useAPI'
import { formatTime } from '../../lib/time'
import { apiSend } from '../../lib/api'
import { CopyHandoff } from '../../components/CopyHandoff'
import { aliasProblem } from '../databases/databaseAlias'
import { AgentRole } from './AgentRole'
import { Toolsets } from './Toolsets'

const tools = [['claude-code', 'Claude Code'], ['cursor', 'Cursor'], ['other', 'Another MCP client']]
const button = 'rounded border min-h-11 px-4 text-sm disabled:opacity-60'
const initial = {
  name: 'claude-code', tool: 'claude-code', databases: [], production: {},
  toolsets: ['core'], wantRows: false,
}

function Tool({ value, update }) {
  return <div className="space-y-2">
    <label className="block">Which tool?
      <select value={value.tool} className="border p-2 rounded ml-2"
        onChange={e => update({ tool: e.target.value, name: e.target.value })}>
        {tools.map(([id, label]) => <option key={id} value={id}>{label}</option>)}
      </select>
    </label>
    <label className="block">Name
      <input className="block w-full border p-2 rounded" value={value.name} autoComplete="off"
        onChange={e => update({ name: e.target.value })} maxLength={63} required />
    </label>
    <p>Start with a letter. Use 2 to 63 lowercase letters, numbers or dashes.</p>
  </div>
}

function Targets({ names, value, update }) {
  function choose(name, checked) {
    const production = { ...value.production }
    if (checked) production[name] = true
    else delete production[name]
    update({ production, databases: names.filter(n => Object.hasOwn(production, n)) })
  }
  return <fieldset className="space-y-2">
    <legend className="font-semibold">Which databases?</legend>
    {names.length === 0 && <p>No eligible databases. <a href="#/setup">Check setup</a></p>}
    {names.map(name => <div className="flex gap-4 items-center flex-wrap" key={name}>
      <label><input type="checkbox" checked={value.databases.includes(name)}
        onChange={e => choose(name, e.target.checked)} /> {name}</label>
      {value.databases.includes(name) && <label>Is this production?
        <select className="border rounded ml-2 py-2" aria-label={'Is ' + name + ' production?'}
          value={String(value.production[name])}
          onChange={e => update({ production: { ...value.production,
            [name]: e.target.value === 'true' } })}>
          <option value="true">Yes or unsure</option>
          <option value="false">No</option>
        </select>
      </label>}
    </div>)}
    {Object.values(value.production).includes(true)
      ? <p>This agent will see query texts and table names of a production database.</p>
      : value.databases.length > 0 && <p>This key excludes production. Databases with no confirmed
        environment may still count as production. This choice never relabels the database.</p>}
  </fieldset>
}

function ReadRows({ value, update }) {
  return <fieldset className="space-y-2">
    <legend className="font-semibold">May it read rows?</legend>
    <label className="block"><input type="radio" name="rows" checked={!value.wantRows}
      onChange={() => update({ wantRows: false })} /> No, only what pg_sage knows</label>
    <label className="block"><input type="radio" name="rows" checked={value.wantRows}
      onChange={() => update({ wantRows: true })} /> Review table access after creating the key</label>
    {value.wantRows && <p>Check the separate login first. Grant only the tables and columns
      needed, with an end date. This step grants no row access.</p>}
  </fieldset>
}

const localAddress = url => /^(?:localhost|127\..*|\[::1\])$/i.test(url.hostname)

function endpoint(values) {
  if (values?.database !== 'all' || typeof values.values?.public_url !== 'string') return null
  const base = values.values.public_url || window.location.origin
  try {
    const url = new URL(base.replace(/\/+$/, '') + '/api/v1/mcp')
    if (url.username || url.password || url.search || url.hash ||
      !['http:', 'https:'].includes(url.protocol)) return null
    return url
  } catch (err) {
    if (err instanceof TypeError) return null
    throw err
  }
}

function ConnectionState({ agent }) {
  const [waiting, setWaiting] = useState(true)
  const [seen, setSeen] = useState('')
  const q = useAPI('/api/v1/agents/' + encodeURIComponent(agent.id) + '/connection',
    waiting && !seen ? 3000 : 0)
  useEffect(() => {
    const timeout = setTimeout(() => setWaiting(false), 600000)
    return () => clearTimeout(timeout)
  }, [])
  const reply = q.data
  if (!seen && reply?.id === agent.id && reply.status === 'active' && reply.last_call_at &&
    Number.isFinite(Date.parse(reply.last_call_at))) setSeen(reply.last_call_at)
  if (seen) return <p role="status">{agent.name} is connected. Key used at {formatTime(seen)}.</p>
  if (q.error || !waiting) return <p role="status">No confirmed connection yet.{' '}
    <button type="button" className="underline" onClick={() => q.refetch()}>Check again</button>
  </p>
  return <p role="status">Waiting for the first call…</p>
}

function Instructions({ result, done }) {
  const { agent, token, url, tool, wantRows } = result
  const server = { url, headers: { Authorization: 'Bearer ' + token.token } }
  if (tool === 'claude-code') server.type = 'http'
  const config = tool === 'other' ? server : { mcpServers: { pg_sage: server } }
  const text = JSON.stringify(config, null, 2)
  return <section className="space-y-3 text-sm">
    <h3 className="font-semibold">Connect {agent.name}</h3>
    <p>Paste into your client’s private MCP configuration. This includes a secret key.
      Keep it out of chats, shared files and source control. It is shown only once.</p>
    <textarea autoComplete="off" readOnly aria-label="Private configuration"
      rows={8} spellCheck={false} value={text} onFocus={e => e.currentTarget.select()}
      className="w-full min-w-0 p-3 border rounded font-mono" />
    <CopyHandoff text={text} label="Copy private configuration" />
    <p>Reload the client and ask it to call get_status.</p>
    <ConnectionState agent={agent} />
    {wantRows && <AgentRole agent={agent} databases={token.databases} />}
    <button type="button" className={button} onClick={done}>Done</button>
  </section>
}

function same(left, right) {
  return Array.isArray(left) && left.length === right.length &&
    new Set(left).size === left.length && right.every(v => left.includes(v))
}

function validReply(result, draft) {
  const { agent, token } = result || {}
  return /^agp_[a-z2-7]{20}$/.test(agent?.id) && agent.name === draft.name &&
    agent.status === 'active' && agent.id === token?.principal_id && token.kind === 'agent' &&
    typeof token.token === 'string' && token.token.length > 0 &&
    same(token.databases, draft.databases) && same(token.scopes, ['read', 'propose']) &&
    same(token.toolsets, draft.toolsets)
}

function Create({ names, finish, cancel }) {
  const [value, set] = useState(initial)
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const lock = useRef(false)
  const update = changes => set(previous => ({ ...previous, ...changes }))
  const q = useAPI('/api/v1/settings/plain?database=all', 0)
  const url = !q.error && endpoint(q.data)
  const ready = url && (url.protocol === 'https:' || localAddress(url)) &&
    /^[a-z][a-z0-9-]{1,62}$/.test(value.name) &&
    value.databases.length && value.databases.every(n => names.includes(n))
  async function submit() {
    if (!ready || lock.current) return
    lock.current = true
    setBusy(true)
    setError('')
    const { wantRows, ...body } = value
    try {
      const result = await apiSend('POST', '/api/v1/agents/connect', body)
      if (!validReply(result, body)) throw new Error('Creation unconfirmed. Refresh the agent list.')
      finish({ ...result, wantRows, tool: body.tool, url: url.href })
    } catch (err) {
      setError(err.message)
      setBusy(false)
      lock.current = false
    }
  }
  return <fieldset className="min-w-0 space-y-4 text-sm" disabled={busy}>
    <Tool value={value} update={update} />
    <Targets names={names} value={value} update={update} />
    <ReadRows value={value} update={update} />
    <Toolsets value={value.toolsets} setValue={toolsets => update({ toolsets })} />
    <Address url={url} query={q} />
    <p>You are responsible for this agent. It can read issues, query texts and table names.
      It can ask for changes. You decide. The key works for 90 days.</p>
    <div className="flex gap-3">
      <button type="button" className={button} disabled={!ready} onClick={submit}>Create</button>
      <button type="button" className={button} onClick={cancel}>Cancel</button>
    </div>
    {error && <p role="alert">{error}</p>}
  </fieldset>
}

function Address({ url, query }) {
  if (query.loading) return <p role="status">Checking the connection address…</p>
  if (!url) return <p role="alert">Check the address of pg_sage in Settings.{' '}
    <button type="button" className="underline" onClick={() => query.refetch()}>Try again</button>
  </p>
  const local = localAddress(url)
  return <div>
    <strong>Confirm the server receiving the key</strong>
    <p className="break-all">{url.href}</p>
    {local && <p>This address works only on this machine.</p>}
    {!local && url.protocol !== 'https:' && <p role="alert">Use HTTPS to protect this connection.</p>}
  </div>
}

export function ConnectAgent({ access, databases, onChange }) {
  const [open, setOpen] = useState(false)
  const [created, setCreated] = useState(null)
  if (!access) return null
  if (!access.available) return <p className="text-sm mb-3">{!access.enabled
    ? 'Agent access is off.' : access.transport === 'stdio'
      ? 'Agent access is available only on this machine through stdio.'
      : 'Agent access over HTTP is unavailable.'}{' '}
    <a href="#/settings/all" className="underline">Review settings</a></p>
  if (!open) return <button type="button" className={button + ' mb-3'}
    onClick={() => setOpen(true)}>Connect a coding agent</button>
  const names = databases.filter(n => !aliasProblem(n))
  return <div className="p-4 min-w-0 border rounded mb-4 max-w-2xl">
    {created ? <Instructions result={created} done={() => {
      setCreated(null); setOpen(false); onChange?.()
    }} /> : <Create names={names} finish={setCreated} cancel={() => setOpen(false)} />}
  </div>
}
