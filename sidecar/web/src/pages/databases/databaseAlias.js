const reserved = new Set(['all', '.', '..'])

export function aliasProblem(name) {
  if (reserved.has(name)) return 'This name is reserved. Choose a different database alias.'
  if (typeof name !== 'string' || !/^[A-Za-z0-9_.-]{1,63}$/.test(name)) {
    return 'Use 1 to 63 letters, digits, dots, underscores or hyphens for the alias.'
  }
  return ''
}
