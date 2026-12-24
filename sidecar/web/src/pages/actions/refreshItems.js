export function splitPhase(plan, steps) {
  if (plan?.origin !== 'generator' || plan.created_by !== 'pg_sage post_upgrade' ||
      !plan.origin_ref?.startsWith('post_upgrade:') ||
      plan.scope?.upgrade_targets?.length !== steps.length) return 0
  let n = 0
  for (const item of steps) {
    if (item.action_type !== 'analyze_table') break
    if (item.ordinal !== n + 1) return 0
    n++
  }
  return n > 1 ? n : 0
}
