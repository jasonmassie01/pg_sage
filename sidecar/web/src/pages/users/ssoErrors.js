// D7: readable messages for the sso_error codes the OAuth callback puts in
// the dashboard URL. Only known codes map to their text; anything else gets
// the generic message, so the URL can never inject text into the page.

const messages = {
  waiting: 'Your sign-in worked. An administrator of pg_sage has to let you in first.',
  not_on_list: 'This account may not use pg_sage. Ask an administrator.',
  link_required: 'An account with this email already exists. Sign in with ' +
    'your password and link SSO from your account page, or ask an ' +
    'administrator for an SSO link.',
  link_conflict: 'This SSO identity cannot be linked to this account. It is ' +
    'already linked to another account, this account is already linked, or ' +
    'the verified email does not match the account email.',
  unverified: 'Your identity provider did not confirm your email address, ' +
    'so pg_sage cannot sign you in with it.',
  not_authorized: 'Your identity provider account is not in a group that is ' +
    'allowed to use pg_sage. Ask an administrator to add you to a mapped group.',
  user_disabled: 'This pg_sage account is deactivated. Ask an administrator ' +
    'to reactivate it.',
  grants_unavailable: 'Your database access from your identity provider groups ' +
    'could not be applied, so pg_sage did not sign you in. Try again, or ask an ' +
    'administrator.',
}

const genericMessage = 'Single sign-on failed. Try again, or sign in with ' +
  'your password.'

export function ssoErrorMessage(code) {
  if (!code) return null
  return Object.hasOwn(messages, code) ? messages[code] : genericMessage
}

// replaceHash rewrites the current history entry's hash without adding an
// entry, so values removed from the URL do not linger in history.
export function replaceHash(hash) {
  const { pathname, search } = window.location
  window.history.replaceState(window.history.state, '', `${pathname}${search}${hash}`)
}

// hashPath is the current hash without its query, e.g. '#/login'.
export function hashPath() {
  return (window.location.hash || '').split('?')[0]
}
