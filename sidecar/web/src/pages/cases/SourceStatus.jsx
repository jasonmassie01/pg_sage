export function SourceStatus({ states }) {
  if (!Array.isArray(states) || states.length === 0) {
    return <span>No issues were returned for this database. This alone does not confirm a healthy database.
      Check collection status.</span>
  }
  const missing = states.filter(s => s.state !== 'on')
  if (!missing.length) return <span>No open issues.</span>
  return <ul className="space-y-1">
    {missing.map(s => <li key={s.source}>
      {s.text || 'This check has not finished yet.'}{' '}
      {s.href?.startsWith('#/') && <a className="underline" href={s.href}>
        {s.state === 'off' ? 'Settings' : 'Check setup'}
      </a>}
    </li>)}
  </ul>
}
