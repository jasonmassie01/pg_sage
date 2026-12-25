// Match the engine's directed prerequisites. Ordinal order only breaks ties
// among runnable stages. A malformed graph must never supply approval advice.
function dependencies(steps, edges) {
  const nodes = new Map(steps.map(s => [s.ordinal, { step: s, parents: [], children: [] }]))
  for (const { from, to } of edges || []) {
    const a = nodes.get(from)
    const b = nodes.get(to)
    if (!a || !b || a.children.includes(b)) return null
    a.children.push(b)
    b.parents.push(a)
  }
  const all = [...nodes.values()]
  const pending = new Map(all.map(n => [n, n.parents.length]))
  const ready = all.filter(n => !n.parents.length)
  for (const node of ready) {
    for (const child of node.children) {
      pending.set(child, pending.get(child) - 1)
      if (!pending.get(child)) ready.push(child)
    }
  }
  return ready.length === steps.length ? all : null
}

const ordered = (a, b) => a.step.ordinal - b.step.ordinal

function follower(node, child, cov, prior) {
  const { ordinal, kind } = child.step
  const others = child.parents.filter(p => p !== node).sort(ordered).map(p => {
    const step = p.step
    return step.kind === 'action' ? step.ordinal : `${step.ordinal} (${step.kind})`
  })
  return { ordinal, kind, rule: cov.get(ordinal), prior: prior?.includes(ordinal), others }
}

export function stageGates(steps, edges, cov, prior) {
  const nodes = dependencies(steps, edges)
  if (!nodes) return null
  const ends = nodes.filter(n => !n.children.length)
  const gates = new Map()
  for (const node of nodes) {
    const { step, parents, children } = node
    const last = !children.length && ends.length === 1
    const next = children.sort(ordered).map(child => follower(node, child, cov, prior))
    const required = parents.sort(ordered).map(p => p.step.ordinal)
    gates.set(step.ordinal, { required, next: last ? null : next })
  }
  return gates
}
