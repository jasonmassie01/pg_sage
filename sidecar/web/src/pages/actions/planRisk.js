import { riskLabel } from '../../lib/riskTier'

// Rank only the tiers that the server can issue for automated plan actions.
// A manual step is never described as low risk merely because pg_sage won't run it.
const tiers = ['safe', 'moderate', 'high']

export function planRisk(steps) {
  const manual = steps.some(s => s.kind === 'operator')
  const actions = steps.filter(s => s.kind === 'action')
  if (!steps.some(s => s.action_risk !== undefined)) {
    return { manual, missing: actions.length > 0 }
  }
  const invalid = steps.some(s => s.kind === 'action'
    ? !tiers.includes(s.action_risk) : s.action_risk !== undefined)
  if (invalid) return { manual, invalid }
  const tier = tiers.findLast(t => actions.some(s => s.action_risk === t))
  return { manual, tier }
}

export function riskText({ invalid, missing, tier }) {
  if (invalid) return 'Risk incomplete'
  if (missing) return 'Risk unreported'
  return tier ? riskLabel(tier) + ' risk' : ''
}

export function stageRisk(step) {
  if (step.kind === 'operator') return 'Operator task'
  if (step.kind === 'check') return 'Check'
  if (step.kind !== 'action') return 'Risk incomplete'
  return riskText(planRisk([step]))
}
