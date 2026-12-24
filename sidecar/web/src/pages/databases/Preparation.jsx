const fleetGuide = 'https://github.com/jasonmassie01/pg_sage/blob/master/docs/fleet.md'

export function SingleDatabase() {
  return <section className="space-y-2" aria-label="Add another database">
    <strong>pg_sage looks after one database here.</strong>
    <details>
      <summary>How to add another database</summary>
      <ol className="list-decimal pl-6 py-2">
        <li>Stop pg_sage.</li>
        <li>Keep the same data volume. Start pg_sage with the same address in{' '}
          <code>SAGE_META_DB</code> instead of <code>SAGE_DATABASE_URL</code>.</li>
        <li>Sign in with your existing password.</li>
        <li>Add both databases on this page.</li>
      </ol>
      <p>That database will hold your logins. While it is offline, you cannot sign in.
        Restoring a backup will restore logins too. For a team, consider a separate small
        database. <a className="underline" href={fleetGuide}>Read the fleet setup guide</a>.</p>
    </details>
  </section>
}
