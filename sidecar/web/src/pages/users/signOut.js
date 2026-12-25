import { jsonWrite } from '../../lib/api'

// A failed request cannot establish whether the session cookie is still valid.
export async function signOut() {
  try {
    const result = await jsonWrite('POST', '/api/v1/auth/logout')
    return result.ok || result.status === 401
  } catch (error) {
    if (error instanceof Error) return false
    throw error
  }
}
