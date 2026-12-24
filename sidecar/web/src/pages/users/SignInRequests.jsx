import { useState } from 'react'
import { useAPI } from '../../hooks/useAPI'
import { jsonWrite, parseError } from '../../lib/api'

import { safeForEmergency } from './emergencyOrigin'

export function EmergencyAccess({ onLogin, location = window.location }) {
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  if (!safeForEmergency(location)) {
    return <p>Emergency access needs https, or a browser on the same machine as pg_sage.</p>
  }

  async function signIn(event) {
    event.preventDefault()
    if (busy) return
    const field = event.currentTarget.elements.emergency
    const password = field.value
    field.value = ''
    setBusy(true)
    setError('')
    try {
      const res = await jsonWrite('POST', '/api/v1/auth/break-glass', { password })
      if (!res.ok) throw await parseError(res)
      const me = await fetch('/api/v1/auth/me', { credentials: 'include' })
      if (!me.ok) throw new Error('The secure cookie was not accepted. Try HTTPS.')
      onLogin(await me.json())
    } catch (err) {
      setError(err.message)
    } finally {
      setBusy(false)
    }
  }

  return <details className="my-3 text-sm">
    <summary>Use emergency access</summary>
    <form className="space-y-2 mt-3" onSubmit={signIn}>
      <label>Emergency password
        <input name="emergency" type="password" required autoComplete="current-password"
          className="block w-full border rounded p-2" />
      </label>
      <p>This signs you in as an administrator for a short time.<br />
        pg_sage records this sign-in and alerts every configured channel.</p>
      {error && <p role="alert">{error}</p>}
      <button type="submit" disabled={busy} className="min-h-11 underline">
        {busy ? 'Signing in…' : 'Sign in and alert everyone'}
      </button>
    </form>
  </details>
}

export function SignInRequest({ user, reload }) {
  const [role, setRole] = useState('viewer')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)

  async function decide(allow) {
    if (busy) return
    setBusy(true)
    setError('')
    try {
      const body = allow ? { approve: true, role } : { disabled: true }
      const res = await jsonWrite('PUT', '/api/v1/users/' + user.id + '/status', body)
      if (!res.ok) throw await parseError(res)
      await reload()
    } catch (err) {
      setError(err.message)
    } finally {
      setBusy(false)
    }
  }

  return <section className="space-y-2 p-3 mb-2 border rounded">
    <strong>{user.email} asks to sign in</strong>
    <p>Verify the person and provider before giving access. Refusing blocks future requests.</p>
    <p className="break-all">{user.sso_issuer}</p>
    <div className="flex gap-3 items-center flex-wrap">
      <label>Role for {user.email}{' '}
        <select className="p-2 border rounded" value={role} disabled={busy}
          onChange={e => setRole(e.target.value)}>
          <option value="viewer">Viewer</option>
          <option value="operator">Operator</option>
          <option value="admin">Administrator</option>
        </select>
      </label>
      <button className="min-h-11 underline" disabled={busy} onClick={() => decide(true)}>
        Let in
      </button>
      <button className="min-h-11 underline" disabled={busy} onClick={() => decide(false)}>
        Refuse
      </button>
    </div>
    {error && <p role="alert">{error}</p>}
  </section>
}

export function SignInReview() {
  const { data } = useAPI('/api/v1/users', 60000)
  const users = Array.isArray(data?.users) ? data.users : []
  const pending = users.filter(u => u.pending_since).length
  const prior = users.filter(u => u.prior_sign_in).length
  return <>
    {pending > 0 && <p className="p-3 mb-2 border rounded">
      {pending} {pending === 1 ? 'person is' : 'people are'} waiting to sign in. Requests expire
      after seven days. <a className="underline" href="#/users">Review requests</a>
    </p>}
    {prior > 0 && <p className="p-3 mb-2 border rounded">
      {prior} {prior === 1 ? 'person' : 'people'} signed in before approvals were available.
      Their access is unchanged. <a className="underline" href="#/users">Check the list</a>
    </p>}
  </>
}
