// Database aliases are opaque. A database may be named just like a tag
// scope or a row that performs navigation in the search results.
export function databaseLabel(name) {
  return /^(?:tag:|all databases(?:$| tagged )|load more$)/i.test(name)
    ? `Database · ${name}` : name
}

// "all" is the fleet scope in the router. Never show an alias that would
// silently widen the scope. Keep exact-case aliases distinct.
export function databaseNames(databases) {
  return new Set((databases || []).map(d => d?.name)
    .filter(n => typeof n === 'string' && n && n !== 'all'))
}
