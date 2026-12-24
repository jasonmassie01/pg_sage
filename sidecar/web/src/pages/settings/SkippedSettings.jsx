// SkippedSettings names each group of saved settings that pg_sage ignores
// because it could not work with them (skipped in GET /config/global). A
// saved value may have no field on these pages any more, so it is removed
// from here. A setup card replaces this line with WRD-01.
export function SkippedSettings({ skipped, onRemove }) {
  const groups = Array.isArray(skipped) ? skipped.filter(s => s?.group) : []
  if (groups.length === 0) return null
  const count = groups.reduce((sum, s) => sum + (s.keys?.length || 1), 0)
  return (
    <div role="alert" data-testid="settings-skipped" className="rounded p-3 text-xs"
      style={{ background: 'var(--bg-card)', border: '1px solid var(--yellow)',
        color: 'var(--text-primary)' }}>
      <strong>pg_sage ignores {count === 1 ? 'one saved setting' : `${count} saved settings`}
      </strong>
      {groups.map(s => (
        <p key={s.group} className="mt-1">
          {s.reason}
          {onRemove && s.keys?.map(key => (
            <button key={key} type="button" className="underline ml-2 py-1"
              onClick={() => onRemove(key)}>Remove {key}</button>
          ))}
        </p>
      ))}
    </div>
  )
}
