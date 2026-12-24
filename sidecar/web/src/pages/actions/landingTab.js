// landingTab picks the tab Actions opens on when no link names one
// (ux-05a win 1): Waiting on you when the role can review and approvals
// wait, else Proposed changes. tab is null while the count is still
// loading; error is the count's read error when the fallback is a guess.
export function landingTab({ canReview = false, pendingCount = 0, loading = false,
  error = null } = {}) {
  if (!canReview) return { tab: 'recommendations', error: null }
  if (Number.isFinite(pendingCount) && pendingCount > 0) return { tab: 'pending', error: null }
  if (loading) return { tab: null, error: null }
  return { tab: 'recommendations', error: error || null }
}

// pendingCountState reads the approval count landingTab needs from the
// Actions queries: the queued rows, managed changes and plans waiting in
// scope, whether any list is still loading, and what failed to load. A
// database whose queue or plans could not be read makes the count a lower
// bound, so it is named as an error, as the tab's ? count does.
export function pendingCountState(q, pendingTotal) {
  const { pending, managed, plans } = q
  const partial = [
    unread('queue', pending.data?.errors, e => e.database),
    unread('plans', plans?.data?.errors, e => e.database || e.source),
  ].filter(Boolean).join('; ')
  return {
    pendingCount: pendingTotal,
    loading: Boolean(pending.loading || managed.loading || plans?.loading),
    error: pending.error || managed.error || plans?.error || partial || null,
  }
}

function unread(what, errors, name) {
  const list = (errors || []).map(e => `${name(e)} (${e.error})`).join(', ')
  return list ? `could not read the ${what} of ${list}` : ''
}
