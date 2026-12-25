// Require robust locators. Existing debt is scoped to the exact file,
// query method and value, with an allowance for that occurrence only.
const lookup = /^(getByText|findByText|queryByText)$/

export function rule(legacy) {
  return {
    meta: { type: 'problem', schema: [] },
    create(context) {
      const file = context.filename.replaceAll('\\', '/')
      const remaining = legacy.filter(([key]) => file === key || file.endsWith('/' + key))
      return {
        CallExpression(node) {
          const method = node.callee.property?.name || node.callee.name
          if (!lookup.test(method)) return
          const value = node.arguments[0]?.value
          if (typeof value !== 'string' || value.trim().split(/\s+/u).length < 5) return
          const i = remaining.findIndex(([, name, text]) => name === method && text === value)
          if (i >= 0) { remaining.splice(i, 1); return }
          context.report({
            node, message: 'Use a role, label or test ID. Keep sentence checks in the copy catalogue.',
          })
        },
      }
    },
  }
}
