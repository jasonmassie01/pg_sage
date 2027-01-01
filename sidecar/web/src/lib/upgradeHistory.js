import { aliasProblem } from '../pages/databases/databaseAlias'

export function savedUpgradeLink(database, choices = {}) {
  const params = new URLSearchParams({ database })
  if (choices.method && choices.method !== 'pg_upgrade') params.set('method', choices.method)
  if (choices.target) params.set('target_database', choices.target)
  return '#/advanced/upgrade/history?' + params
}

// A picker change can remove the query entirely. Require a named link
// before a saved read, even when only one member remains.
export function savedUpgradeRequest(route) {
  const start = route?.indexOf('?') ?? -1
  if (start < 0) return null
  const params = new URLSearchParams(route.slice(start + 1))
  const slots = ['database', 'method', 'target_database']
  for (const name of params.keys()) {
    if (!slots.includes(name) || params.getAll(name).length !== 1) return null
  }
  const database = params.get('database')
  const method = params.get('method') ?? 'pg_upgrade'
  const target = params.get('target_database') ?? ''
  if (aliasProblem(database) || !['pg_upgrade', 'logical', 'blue_green'].includes(method)) {
    return null
  }
  if (params.has('target_database') && aliasProblem(target)) return null
  return { database, choices: { method, target, major: '' } }
}
