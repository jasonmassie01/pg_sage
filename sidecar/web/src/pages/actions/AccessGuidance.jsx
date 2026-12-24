export function AccessGuidance({ report, onCheck }) {
  if (!report) return null
  return (
    <section aria-label="Access needed" className="space-y-2 rounded border p-3 text-sm"
      style={{ borderColor: 'var(--border)' }}>
      <p className="font-semibold">{report.reason}</p>
      {report.fix && <p>{report.fix}</p>}
      {report.script && (
        <details>
          <summary className="cursor-pointer underline">Review the SQL with an administrator</summary>
          <p>Run this in the target database only after reviewing the access it grants.</p>
          <pre className="overflow-x-auto p-2">{report.script}</pre>
          {report.take_back && <>
            <p>Remove only the permissions added by this script</p>
            <pre className="overflow-x-auto p-2">{report.take_back}</pre>
          </>}
        </details>
      )}
      {onCheck && <button type="button" className="rounded border px-3 py-1.5" onClick={() => onCheck()}>
        Check access again
      </button>}
    </section>
  )
}
