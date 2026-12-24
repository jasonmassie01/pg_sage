import { useRef, useState } from 'react'
import { checkAgentLogin } from './agentsApi'
import { Button, ErrorBox, Section, inputStyle, muted } from './ui'

function LoginPreparation({ id, database, name }) {
  const [reply, setReply] = useState(null)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState(null)
  const lock = useRef(false)
  async function run(revision) {
    if (lock.current) return
    lock.current = true
    setBusy(true)
    setReply(null)
    setError(null)
    try {
      const data = await checkAgentLogin(id, database, revision)
      if (data?.database !== database || data.principal_id !== id ||
          typeof data.target !== 'string' || !data.target || typeof data.ready !== 'boolean' ||
          !/^[a-f0-9]{64}$/.test(data.revision) ||
          (revision && (revision !== data.revision || !/^[1-9]\d*$/.test(data.action_id)))) {
        throw new Error('Login status is uncertain. Check the agent and action history.')
      }
      setReply(data)
    } catch (err) {
      setError(err)
    } finally {
      setBusy(false)
      lock.current = false
    }
  }
  return <>
    <Button onClick={() => run()} disabled={busy}>Check login</Button>
    {busy && <p role="status">Checking the database login…</p>}
    <ErrorBox error={error} />
    {reply && <LoginReview {...{ reply, name, run, busy }} />}
  </>
}

function LoginReview({ reply, name, run, busy }) {
  return <div className="mt-3 text-sm" role="status">
    <p>{name} on {reply.database} · PostgreSQL database {reply.target}</p>
    {reply.action_id ? <p>Login prepared. Action {reply.action_id}. Review grants below.</p>
      : reply.ready && <>
        <p>This creates or updates the agent’s cluster roles and allows a connection to
          this database. Review table and column grants separately.</p>
        <Button onClick={() => run(reply.revision)} disabled={busy}>Prepare login</Button>
      </>}
    {reply.problems?.map((msg, i) => <p key={i}>Setup blocked. The database role {msg}</p>)}
    {reply.warnings?.map((msg, i) => <p key={i}>Review this setting or owned object — {msg}</p>)}
  </div>
}

export function AgentRole({ agent, databases = [] }) {
  const [choice, setChoice] = useState('')
  const database = databases.includes(choice) ? choice : databases[0]
  if (!database || database === 'all') return null
  return <Section title="Database login">
    <p className="text-sm mb-2" style={muted}>Check whether pg_sage can prepare a login.
      The first check makes no changes.</p>
    <label>Login database
      <select value={database} style={inputStyle} className="mx-2 mb-2 p-2 rounded"
        onChange={e => setChoice(e.target.value)}>
        {databases.map(d => <option key={d}>{d}</option>)}
      </select>
    </label>
    <LoginPreparation key={JSON.stringify([agent.id, database])}
      id={agent.id} database={database} name={agent.name} />
  </Section>
}
