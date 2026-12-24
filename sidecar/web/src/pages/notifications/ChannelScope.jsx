export function ChannelScope({ available, chosen: selection, onChange }) {
  const chosen = selection || []
  const scoped = selection === null || chosen.length > 0
  const names = [...new Set([...available, ...chosen])].sort()
  return <fieldset className="space-y-2 text-sm">
    <legend className="font-semibold">For these databases</legend>
    <div className="flex flex-wrap gap-4">
      <label><input type="checkbox" checked={!scoped} onChange={() => {
        onChange(scoped ? [] : null)
      }} /> All databases</label>
      {names.map(db => <label key={db}>
        <input type="checkbox" value={db} checked={chosen.includes(db)}
          onChange={e => {
            const names = e.target.checked ? [...chosen, db] : chosen.filter(n => n !== db)
            onChange(names.length ? names : null)
          }} /> <bdi>{db}</bdi>
      </label>)}
    </div>
    {scoped && !chosen.length && <p role="alert">
      Select a database or choose All databases before saving.
    </p>}
    <p className="text-xs">An alert goes out for urgent issues. Turn on requests for
      approval in Rules. The weekly note goes to channels that support it.</p>
  </fieldset>
}
