export function Support({ source, database }) {
  const end = new Date(source.support?.ends)
  const { status, provider } = source.support || {}
  const version = source.major + (source.version_num ? '.' + source.version_num % 10000 : '')
  let message = 'pg_sage does not know the end date for this host.'
  if (Number.isFinite(end.getTime())) {
    const date = end.toLocaleDateString('en-GB', {
      day: 'numeric', month: 'short', year: 'numeric', timeZone: 'UTC',
    })
    if (status === 'ended') message = ['rds', 'aurora'].includes(provider)
      ? `Normal support ended on ${date}. Check your host’s extended support charges.`
      : `Version ${source.major} has had no fixes since ${date}.`
    if (status === 'supported') message = `Version ${source.major} gets fixes until ${date}.`
  }
  return <p>{database} runs Postgres {version}. {message}</p>
}

export function CurrentVersion({ result, database }) {
  const { newest_offered_major: offered, community_major: community } = result
  if (offered > 0 && offered < community) {
    return <p>Your provider offers upgrades through Postgres {offered}.
      The newest community release known to pg_sage is Postgres {community}.</p>
  }
  if (result.source.major > result.newest_major) {
    return <p>This version is newer than pg_sage can assess. No upgrade checks ran.</p>
  }
  return <p>{database} runs the newest version that pg_sage knows.</p>
}

export function CopyHelp({ result }) {
  const { provider, source, method } = result
  if (provider !== 'self-managed' || method !== 'pg_upgrade' ||
      source.major < 14 || source.major > 18) return null
  return <details className="rounded border p-4 space-y-2 [overflow-wrap:anywhere]">
    <summary className="cursor-pointer font-semibold">Check an isolated copy</summary>
    <p>On the host running a stable source copy, use a private Unix socket with TCP disabled.
      Keep applications disconnected. Start with <code>pg_sage upgrade-copy --help</code>.</p>
    <p>Add <code>--runbook</code> to the read-only scan for shared settings, text risks
      and rehearsal steps. Check role defaults separately. The scan does not run an upgrade.</p>
    <p>Rehearse the full upgrade and test fallback before accepting new writes.</p>
  </details>
}
