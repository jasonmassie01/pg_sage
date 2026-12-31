import { aliasProblem } from '../pages/databases/databaseAlias'
import { formatTime } from '../lib/time'

const red = new Set(['act_now', 'unreachable'])
const reportable = new Set([...red, 'cant_tell', 'stopped', 'issues'])

function target(row) {
  const query = new URLSearchParams({ database: row.name })
  if (row.state === 'unreachable' || row.state === 'cant_tell') {
    return '#/database?' + query
  }
  return '#/issues?' + query
}

// Use the ranked, grant-filtered rows of the inventory read that supplied
// the picker. A pinned task stays pinned even if another database is down.
export function StatusStrip(props) {
  const ai = props.home && !props.error && props.data?.home?.ai_problem
  return <>
    <DatabaseStatus {...props} />
    {typeof ai?.text === 'string' && ai.text && <p role="status" className="mb-3 text-sm">
      {ai.text}{' '}
      {props.admin && <a href="#/settings?section=ai" className="underline">
        Check AI connection
      </a>}
    </p>}
  </>
}

function FleetCount({ rows }) {
  const affected = new Set()
  const urgent = new Set()
  for (const row of rows) {
    if (reportable.has(row.state)) affected.add(row.name)
    if (red.has(row.state)) urgent.add(row.name)
  }
  if (affected.size < 2) return null
  return <p className="text-sm font-medium">
    {affected.size} databases need attention · {urgent.size} urgent
  </p>
}

function DatabaseStatus({ database, data, error, home, tag }) {
  const list = data?.home?.databases
  if (error || tag || !Array.isArray(list)) return null
  const valid = list.filter(row => row?.sentence && !aliasProblem(row.name))
  const selected = database === 'all'
    ? valid.find(row => red.has(row.state)) || valid.find(row => reportable.has(row.state))
    : valid.find(row => row.name === database)
  const other = database !== 'all' && valid.find(row => row !== selected && red.has(row.state))
  if (!selected || (!other && !reportable.has(selected.state))) return null
  if (!home && !other && !red.has(selected.state)) return null
  const urgent = red.has(selected.state)
  const show = urgent || home && reportable.has(selected.state)
  return <aside aria-label="Database status" className="mb-3 rounded border px-3 py-2 space-y-2"
    style={{ borderColor: urgent ? 'var(--red)' : 'var(--border)' }}>
    {database === 'all' && <FleetCount rows={valid} />}
    {show && <div className="flex flex-wrap gap-x-4 gap-y-1 items-center">
      <strong role={urgent ? 'alert' : 'status'}>{selected.sentence}</strong>
      {selected.last_check && <span className="text-sm">
        Last check {formatTime(selected.last_check)}
      </span>}
      <a className="underline min-h-11 inline-flex items-center" href={target(selected)}>
        {['unreachable', 'cant_tell'].includes(selected.state) ? 'Check connection' : 'Open issues'}
      </a>
    </div>}
    {other && <p className="text-sm">
      Another database needs attention.{' '}
      <a className="underline" href={target(other)}>Check {other.name}</a>
    </p>}
  </aside>
}
