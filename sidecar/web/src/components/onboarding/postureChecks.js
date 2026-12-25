export const POSTURE = 'agent_posture'

// Older first looks encoded a detector row limit only in Outcome.Note().
// Ignore the original failure appended by a successful retry.
function gapLabel(check, items) {
  if (typeof check.rule !== 'string' || !check.rule.trim()) return 'identifier unavailable'
  if (check.status === 'degraded') return 'could not run'
  if (check.note != null && typeof check.note !== 'string') return 'unknown result'
  const note = check.retried ? check.note?.split('first attempt: ')[0] : check.note
  if (check.truncated || note?.includes('later rows not checked')) return 'partial'
  if (check.status === 'finding') {
    return items.some(item => item.rule === check.rule) ? null : 'details missing'
  }
  return check.status === 'ok' ? null : 'unknown result'
}

export function postureChecks(report) {
  const checks = (report.checks || []).filter(c => c?.section === POSTURE)
  const items = (report.items || []).filter(i => i?.section === POSTURE)
  const gaps = []
  const completed = []
  for (const check of checks) {
    const label = gapLabel(check, items)
    if (label) gaps.push({ check, label })
    else completed.push(check.rule)
  }
  return { checks, items, gaps, completed }
}
