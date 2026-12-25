// Restart polling has to distinguish a new process from the former session.
// Health is a status-only endpoint and may respond before login is available.
const endpoint = '/api/v1/restart'

export async function sendRestart(method, body, signal) {
  const res = await fetch(endpoint, {
    method, ...(signal && { signal }), credentials: 'include', headers: { 'Content-Type': 'application/json' },
    ...(body && { body: JSON.stringify(body) }),
  })
  if (method === 'GET' && res.status === 401) return { status: 'restarting' }
  if (res.status === 501) throw new Error('Restart not supported: no supervisor configured')
  const data = await res.json().catch(err => {
    if (err instanceof SyntaxError) return {}
    throw err
  })
  if (!res.ok) throw new Error(data.error || 'Restart failed')
  return data
}

export async function serviceReady(signal) {
  const res = await fetch('/health', { cache: 'no-store', signal })
  return res.ok
}
