const guidance = {
  delivery_failed: 'The last delivery failed on a destination for urgent messages.',
  no_route: 'pg_sage has no way to reach you about urgent problems.',
  untested: 'Urgent messages have no confirmed delivery yet.',
  unknown: 'pg_sage could not check whether urgent messages can reach you.',
}

export function MessageHealth({ state }) {
  const text = guidance[state?.code]
  if (typeof text !== 'string') return null
  return <aside className="rounded border p-3 text-sm"
    role={state.code === 'delivery_failed' ? 'alert' : 'status'}>
    <p>{text} {state.count > 1 && 'Check message coverage for ' + state.count + ' databases.'}</p>
    <a className="underline min-h-11 inline-flex items-center" href="#/messages">
      Review destinations and send a test
    </a>
  </aside>
}
