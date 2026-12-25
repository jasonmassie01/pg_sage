import { useState, useEffect, useRef } from 'react'
import { hashParam } from './users/ssoApi'
import { hashPath, replaceHash, ssoErrorMessage } from './users/ssoErrors'
import { EmergencyAccess } from './users/SignInRequests'
import { FirstSignIn } from './users/FirstSignIn'
import { jsonWrite } from '../lib/api'
import { useAPI } from '../hooks/useAPI'

const providerLabels = {
  google: 'Google',
  github: 'GitHub',
  oidc: 'SSO',
  entra: 'Microsoft Entra',
  okta: 'Okta',
}

// How often the login page re-reads SSO readiness while it is not ready.
const SSO_READY_POLL_MS = 30000

export function LoginPage({ onLogin }) {
  const help = useRef(null)
  const [email, setEmail] = useState('')
  const [password, setPassword] = useState('')
  const [error, setError] = useState(null)
  const [loading, setLoading] = useState(false)
  const [oauthConfig, setOauthConfig] = useState(null)
  const [oauthLoading, setOauthLoading] = useState(false)
  // A failed SSO callback redirects here with an sso_error code (D7).
  const [ssoError] = useState(() => ssoErrorMessage(hashParam('sso_error')))

  useEffect(() => {
    if (hashParam('sso_error')) replaceHash(hashPath())
  }, [])

  useEffect(() => {
    fetch('/api/v1/auth/oauth/config')
      .then(res => res.ok ? res.json() : null)
      .then(data => setOauthConfig(data))
      .catch(() => setOauthConfig(null))
  }, [])

  // SSO that is enabled but not ready (the identity provider could not be
  // reached) recovers on the server without a restart: ask again until it
  // is ready so the button comes back without a reload (apiauth-07).
  const ssoNotReady = oauthConfig?.enabled && oauthConfig.ready === false
  useEffect(() => {
    if (!ssoNotReady) return undefined
    const timer = setInterval(() => {
      fetch('/api/v1/auth/oauth/config')
        .then(res => res.ok ? res.json() : null)
        .then(data => { if (data) setOauthConfig(data) })
        .catch(() => { /* keep the last answer; the next tick asks again */ })
    }, SSO_READY_POLL_MS)
    return () => clearInterval(timer)
  }, [ssoNotReady])

  const { data: reach, stale: uncertain } = useAPI('/api/v1/reachability', 15000)
  const away = reach?.state === 'unreachable' && !uncertain
  const since = Date.parse(reach?.since)
  const sinceText = Number.isFinite(since)
    ? ' since ' + new Date(since).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })
    : ''

  async function handleSubmit(e) {
    e.preventDefault()
    if (away || loading) return
    setError(null)
    setLoading(true)
    try {
      const res = await jsonWrite('POST', '/api/v1/auth/login?tz=' +
        encodeURIComponent(Intl.DateTimeFormat().resolvedOptions().timeZone), { email, password })
      if (res.status === 401 || res.status === 429) {
        if (help.current) help.current.open = true
      }
      if (!res.ok) {
        // The error body may not be JSON (e.g. a 404 plaintext page when
        // auth routes aren't registered, or a proxy error page). Guard
        // the parse so the user sees the status instead of a cryptic
        // "Unexpected token" from a thrown JSON parse (LIVE-05).
        const hint = {
          401: 'That email or password is not right.',
          429: 'There were too many tries to sign in. Wait before trying again.',
        }
        let message = hint[res.status] || `Login failed (${res.status})`
        try {
          const data = await res.json()
          if (typeof data?.error === 'string' && data.error) {
            message = data.error
            if (typeof data.fix === 'string' && data.fix) message += ` ${data.fix}`
          }
        } catch (readError) {
          // A proxy may answer in plain text. Keep the status-based message.
          if (readError?.name === 'AbortError') throw readError
        }
        throw new Error(message)
      }
      const user = await res.json()
      onLogin(user)
    } catch (err) {
      setError(err.message)
    } finally {
      setLoading(false)
    }
  }

  async function handleOAuthLogin() {
    setError(null)
    setOauthLoading(true)
    try {
      const res = await fetch('/api/v1/auth/oauth/authorize', {
        credentials: 'include',
      })
      if (!res.ok) {
        const data = await res.json()
        throw new Error(data.error || 'OAuth unavailable')
      }
      const { url } = await res.json()
      window.location.href = url
    } catch (err) {
      setError(err.message)
      setOauthLoading(false)
    }
  }

  const providerLabel = oauthConfig?.provider
    ? (providerLabels[oauthConfig.provider] || oauthConfig.provider)
    : 'SSO'

  return (
    <div className="sage-login-surface flex items-center justify-center min-h-screen"
      style={{ background: 'var(--bg-main)' }}>
      <div className="sage-login-card w-full max-w-sm p-8 rounded-lg shadow-lg"
        style={{
          background: 'var(--bg-card)',
          border: '1px solid var(--border)',
        }}>
        <h1 className="text-2xl font-bold mb-6 text-center"
          style={{ color: 'var(--accent)' }}>
          pg_sage
        </h1>
        <form onSubmit={handleSubmit} className="flex flex-col gap-4">
          {away && (
            <div role="status" className="text-sm p-3 rounded"
              style={{ background: 'var(--bg-main)', color: 'var(--text-primary)' }}>
              pg_sage cannot reach its database{sinceText}. It keeps trying.
              {' '}You can sign in when the database answers.
            </div>
          )}
          {ssoError && !error && !away && (
            <div className="text-sm p-3 rounded"
              data-testid="sso-error"
              role="alert"
              style={{
                background: 'rgba(239,68,68,0.1)',
                color: 'var(--red)',
                border: '1px solid rgba(239,68,68,0.3)',
              }}>
              {ssoError}
            </div>
          )}
          {error && (
            <div className="text-sm p-3 rounded"
              data-testid="login-error"
              role="alert"
              style={{
                background: 'rgba(239,68,68,0.1)',
                color: 'var(--red)',
                border: '1px solid rgba(239,68,68,0.3)',
              }}>
              {error}
            </div>
          )}
          <div>
            <label htmlFor="login-email" className="block text-sm mb-1"
              style={{ color: 'var(--text-secondary)' }}>
              Email
            </label>
            <input
              type="text"
              id="login-email"
              autoComplete="username"
              data-testid="login-email"
              value={email}
              onChange={e => setEmail(e.target.value)}
              required
              className="w-full px-3 py-2 rounded text-sm"
              style={{
                background: 'var(--bg-main)',
                border: '1px solid var(--border)',
                color: 'var(--text-primary)',
              }}
            />
          </div>
          <div>
            <label htmlFor="login-password" className="block text-sm mb-1"
              style={{ color: 'var(--text-secondary)' }}>
              Password
            </label>
            <input
              type="password"
              id="login-password"
              autoComplete="current-password"
              data-testid="login-password"
              value={password}
              onChange={e => setPassword(e.target.value)}
              required
              className="w-full px-3 py-2 rounded text-sm"
              style={{
                background: 'var(--bg-main)',
                border: '1px solid var(--border)',
                color: 'var(--text-primary)',
              }}
            />
          </div>
          <button
            type="submit"
            data-testid="login-submit"
            disabled={loading || away}
            className="w-full py-2 rounded text-sm font-medium"
            style={{
              background: 'var(--accent-solid)',
              color: '#fff',
              opacity: loading || away ? 0.6 : 1,
            }}>
            {loading ? 'Signing in...' : 'Sign In'}
          </button>
        </form>

        <details className="my-3 text-sm">
          <summary>Forgot your local administrator password?</summary>
          <p className="mt-2">On the computer running pg_sage, use the same settings
            as at startup and run <code>pg_sage reset-password</code>. In Docker use{' '}
            <code>docker exec pg_sage pg_sage reset-password</code>.</p>
          <p className="mt-2">This signs you out everywhere. Use the temporary password
            once and choose a new one. For single sign-on, contact your identity provider.</p>
        </details>

        {oauthConfig?.reason === 'misconfigured' && (
          <p role="status">Sign-in with {providerLabel} is not set up correctly.</p>
        )}
        {oauthConfig?.emergency && <EmergencyAccess onLogin={onLogin} />}
        {oauthConfig?.enabled && (
          <>
            <div className="flex items-center gap-3 my-4">
              <div className="flex-1 h-px"
                style={{ background: 'var(--border)' }} />
              <span className="text-xs"
                style={{ color: 'var(--text-secondary)' }}>or</span>
              <div className="flex-1 h-px"
                style={{ background: 'var(--border)' }} />
            </div>
            <button
              onClick={handleOAuthLogin}
              data-testid="oauth-login"
              disabled={oauthLoading || ssoNotReady || away}
              title={ssoNotReady ? oauthConfig.reason : undefined}
              className="w-full py-2 rounded text-sm font-medium"
              style={{
                background: 'transparent',
                color: 'var(--text-primary)',
                border: '1px solid var(--border)',
                opacity: oauthLoading || ssoNotReady || away ? 0.6 : 1,
              }}>
              {ssoNotReady
                ? 'SSO temporarily unavailable'
                : oauthLoading
                  ? 'Redirecting...'
                  : `Sign in with ${providerLabel}`}
            </button>
          </>
        )}
        <FirstSignIn helpRef={help} />
      </div>
    </div>
  )
}
