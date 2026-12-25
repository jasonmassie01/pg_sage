import { useState } from 'react'
import { useAPI } from '../hooks/useAPI'
import { Dialog } from '../components/Dialog'
import { DatabaseForm } from './databases/DatabaseForm'
import { DatabaseTable } from './databases/DatabaseTable'
import { CSVImport } from './databases/CSVImport'
import { DeleteConfirm } from './databases/DeleteConfirm'
import { FleetFindings } from './databases/FleetFindings'
import { DiscoveredDatabases } from './databases/DiscoveredDatabases'
import { LeaderBadge } from './databases/LeaderBadge'
import { SingleDatabase } from './databases/Preparation'
import { joinRuntime } from './databases/runtimeStatus'
import { ReadOnlyFleet, ReadOnlyFleetTable } from './databases/ReadOnlyFleet'
import { TabList, TabPanel } from '../components/Tabs'
import { FleetOverview } from './fleet/FleetOverview'

// scopeTag is the header tag scope (ux-10b): the fleet tables open filtered
// by it, and a new tag scope starts them over.
// fleet, database and initialTab feed the Health & readiness tab (ux-11):
// App's fleet query, the scoped database and the route's ?tab=.
export function DatabasesPage({ registrationID = '', ...props }) {
  if (registrationID !== '') return <DiscoveredDatabases registrationID={registrationID} />
  return <FleetManagement {...props} />
}

function FleetManagement({
  onSelectDatabase, scopeTag = '', fleet, database = 'all', initialTab = '',
}) {
  const initialTags = scopeTag ? [scopeTag] : []
  const [notice, setNotice] = useState(null)
  const [dismissed, setDismissed] = useState(null)
  const fleetData = useFleetInventory(fleet)
  const { databases, readOnly, readOnlySource, writeGuidance, loading, configFileDBs,
    runtimeDBs, runtimeAvailable, inventoryComplete, refreshManaged } = fleetData
  const error = notice || (dismissed !== fleetData.error && fleetData.error)
  const setError = message => {
    setNotice(message)
    setDismissed(message ? null : fleetData.error)
  }
  const fetchDatabases = () => {
    setNotice(null)
    setDismissed(null)
    fleetData.refresh()
  }
  const [showForm, setShowForm] = useState(false)
  const [editingDB, setEditingDB] = useState(null)
  const [showImport, setShowImport] = useState(false)
  const [deleteTarget, setDeleteTarget] = useState(null)
  const [chosenTab, setTab] = useState(initialTab)
  const tab = fleetTabKeys(readOnly).includes(chosenTab) ? chosenTab : 'databases'

  function reloadRegistration() {
    setDeleteTarget(null)
    fetchDatabases()
  }

  function handleEdit(db) {
    setEditingDB(db)
    setShowForm(true)
  }

  function handleFormClose() {
    setShowForm(false)
    setEditingDB(null)
  }

  function handleImportClose() {
    setShowImport(false)
    fetchDatabases()
  }

  const inventory = [...new Map([...databases, ...configFileDBs]
    .map(db => [db.name, db])).values()]
  const connected = runtimeDBs.filter(db => db.status?.connected === true).length
  const { runtimeFor } = joinRuntime(readOnly ? [] : databases, runtimeDBs)

  return (
    <div className="space-y-4">
      <div>
        <h2 className="text-sm font-semibold flex items-center gap-2"
          style={{ color: 'var(--text-primary)' }}>
          Fleet <LeaderBadge />
        </h2>
        <p className="text-sm" data-testid="fleet-page-description"
          style={{ color: 'var(--text-secondary)' }}>
          Your monitored Postgres databases, connection health, and registration sources.
          Analyzer checks find tuning opportunities. SRE investigations produce
          durable issues; supported actions follow the configured approval policy.
        </p>
      </div>

      {error && (
        <div role="alert" data-testid="fleet-load-error" className="text-sm p-3 rounded"
          style={{
            background: 'rgba(239,68,68,0.1)',
            color: 'var(--red)',
            border: '1px solid rgba(239,68,68,0.3)',
          }}>
          {error}
          <button className="ml-2 underline" onClick={fetchDatabases}>Retry inventory</button>
          <button className="ml-2 underline"
            onClick={() => setError(null)}>dismiss</button>
        </div>
      )}

      {!loading && (
        <div className="grid gap-3 sm:grid-cols-3" data-testid="fleet-inventory-summary">
          <InventoryMetric label="Known databases" value={inventory.length}
            detail={inventoryComplete ? 'Inventory loaded' : 'Inventory may be incomplete'} />
          <InventoryMetric label="Runtime connections" value={runtimeAvailable ? `${connected} / ${runtimeDBs.length}` : 'Unavailable'}
            detail={runtimeAvailable ? 'Connected / reported by collector' : 'Retry inventory to read connection status'} />
          <InventoryMetric label="Registration" value={['yaml', 'single'].includes(readOnlySource) ? 'Config file'
            : readOnlySource === 'unavailable' ? 'Unverified' : 'Config + UI'}
            detail={readOnlySource === 'single' ? 'Single database'
              : readOnly ? 'Read-only inventory' : 'UI registration available'} />
        </div>
      )}

      {loading && (
        <div data-testid="fleet-loading" className="text-sm p-3"
          style={{ color: 'var(--text-secondary)' }}>
          Loading fleet configuration...
        </div>
      )}

      {!loading && readOnlySource === 'single' && <SingleDatabase />}
      {!loading && readOnly && readOnlySource !== 'single' && (
        <div
          data-testid="fleet-read-only"
          className="text-sm p-3 rounded"
          style={{
            background: 'var(--bg-card)',
            color: 'var(--yellow)',
            border: '1px solid var(--yellow)',
          }}
        >
          {readOnlySource === 'yaml'
            ? <>Fleet membership is read-only in YAML fleet mode. To add, edit,
              or remove databases, {writeGuidance}.</>
            : <>Showing the runtime inventory in read-only mode. Registration settings
              could not be verified; retry inventory to restore management controls.</>}
        </div>
      )}

      {!loading && !readOnly && tab !== 'discovered' && <div className="flex gap-3">
        <button onClick={() => { setEditingDB(null); setShowForm(true) }}
          data-testid="add-database-button"
          className="px-4 py-1.5 rounded text-sm font-medium"
          style={{ background: 'var(--accent-solid)', color: '#fff' }}>
          Add Database
        </button>
        <button onClick={() => setShowImport(true)}
          data-testid="import-csv-button"
          className="px-4 py-1.5 rounded text-sm font-medium"
          style={{
            background: 'var(--bg-card)',
            color: 'var(--text-primary)',
            border: '1px solid var(--border)',
          }}>
          Import CSV
        </button>
      </div>}

      {showForm && !readOnly && (
        <RegistrationDialog key={editingDB?.id ?? 'new'} db={editingDB}
          onClose={handleFormClose} onSaved={() => { handleFormClose(); fetchDatabases() }} />
      )}

      {showImport && (
        <CSVImport onClose={handleImportClose}
          onError={setError} />
      )}

      {deleteTarget && (
        <DeleteConfirm db={deleteTarget} onRemoved={reloadRegistration}
          onRefresh={reloadRegistration} onCancel={() => setDeleteTarget(null)} />
      )}

      {!loading && !readOnly && tab !== 'discovered' && configFileDBs.length > 0 && (
        <div className="space-y-2">
          <p className="text-sm" data-testid="config-file-note"
            style={{ color: 'var(--text-secondary)' }}>
            From the config file (edit the YAML file to change these):
          </p>
          <ReadOnlyFleet databases={configFileDBs}
            testId="config-file-databases" onSelectDatabase={onSelectDatabase} />
        </div>
      )}

      {!loading && <FleetTabs tab={tab} onChange={setTab} readOnly={readOnly} />}

      {!loading && tab === 'readiness' && (
        <TabPanel id="fleet" active={tab}>
          <FleetOverview database={database} fleet={fleet} onSelectDB={onSelectDatabase} />
        </TabPanel>
      )}

      {!loading && tab !== 'readiness' && (
        <TabPanel id="fleet" active={tab} className="space-y-4">
          {tab === 'databases' && inventory.length > 0 && <FleetHelp readOnly={readOnly} />}
          {readOnly ? (
            <ReadOnlyFleetTable key={scopeTag} databases={databases} initialTags={initialTags}
              onSelectDatabase={onSelectDatabase} />
          ) : tab === 'discovered' ? <VisitTab scopeTag={scopeTag} /> : databases.length > 0 ? (
            <DatabaseTable key={scopeTag} databases={databases} initialTags={initialTags}
              onEdit={handleEdit}
              onDelete={setDeleteTarget}
              onError={setError}
              runtimeFor={runtimeFor} runtimeKnown={runtimeAvailable}
              onSelectDatabase={onSelectDatabase} onChanged={refreshManaged} />
          ) : null}
        </TabPanel>
      )}

      {!loading && tab !== 'discovered' && inventoryComplete && inventory.length === 0 && (
        <div data-testid="fleet-inventory-empty" className="rounded-lg p-8 text-center text-sm" style={{
          background: 'var(--bg-card)', color: 'var(--text-secondary)', border: '1px solid var(--border)',
        }}>
          {readOnly
            ? `No databases are configured. To add a database, ${writeGuidance}.`
            : 'No databases configured yet. Click "Add Database" to get started.'}
        </div>
      )}

      {!loading && tab !== 'discovered' && <FleetFindings onSelectDatabase={onSelectDatabase} />}
    </div>
  )
}

function VisitTab({ scopeTag }) {
  if (!scopeTag) return <DiscoveredDatabases />
  return <div className="text-sm space-y-2">
    <p>Visits cover the whole fleet. The tag filter does not apply here.</p>
    <a className="underline" href="#/manage-databases?tab=discovered">Open all visits</a>
  </div>
}

function RegistrationDialog({ db, onClose, onSaved }) {
  const [error, setError] = useState(null)
  return <Dialog open title={db ? `Edit ${db.name}` : 'Add Database'} onClose={onClose}
    width={820} testId="registration-dialog">
    {error && <p role="alert" style={{ color: 'var(--red)' }}>{error}</p>}
    <DatabaseForm db={db} onClose={onClose} onSaved={onSaved}
      onError={setError} showHeading={false} />
  </Dialog>
}

function readError(query, label) {
  if (!query.error) return null
  const status = query.errorStatus ? ` (HTTP ${query.errorStatus})` : ''
  return `Failed to load ${label}${status}. ${query.error}`
}

function inventoryRows(query, label) {
  if (query.loading) return { rows: [] }
  if (query.error) return { rows: [], error: readError(query, label) }
  const rows = query.data?.databases
  if (rows === null) return { rows: [] }
  if (!Array.isArray(rows) || rows.some(db => typeof db?.name !== 'string' || !db.name)) {
    return { rows: [], error: `Invalid ${label} response` }
  }
  return { rows }
}

// The runtime inventory stays available even when registration settings fail.
function useFleetInventory(shared) {
  const config = useAPI('/api/v1/config/global', 0)
  const supplied = typeof shared?.refetch === 'function'
  const own = useAPI(supplied ? null : '/api/v1/databases', 30000)
  const runtime = supplied ? shared : own
  const data = config.data
  const valid = data && typeof data === 'object' && !Array.isArray(data)
  const configError = readError(config, 'fleet configuration') ||
    (!config.loading && !valid ? 'Invalid fleet configuration response' : null)
  const yaml = data?.read_only === true
  const single = runtime.data?.registration_mode === 'single'
  const editable = valid && !configError && !yaml && !single
  const managed = useAPI(editable ? '/api/v1/databases/managed' : null, 30000)
  const live = inventoryRows(runtime, 'runtime database inventory')
  const stored = editable ? inventoryRows(managed, 'managed database registrations') : { rows: [] }
  const readOnly = !editable || Boolean(stored.error)
  const names = new Set(stored.rows.map(db => db.name))
  const { unjoined } = joinRuntime(stored.rows, live.rows)
  const error = [configError, live.error, stored.error].filter(Boolean).join('. ')
  return {
    loading: config.loading || runtime.loading || managed.loading,
    databases: readOnly ? live.rows : stored.rows,
    readOnly, readOnlySource: single ? 'single' : yaml ? 'yaml' : readOnly ? 'unavailable' : null,
    writeGuidance: data?.write_guidance || 'edit the YAML file',
    runtimeDBs: live.rows, runtimeAvailable: !live.error,
    configFileDBs: readOnly ? [] : unjoined.filter(db => !names.has(db.name)),
    error, inventoryComplete: !error,
    refreshManaged: managed.refetch,
    refresh: () => Promise.all([config.refetch(), runtime.refetch(), managed.refetch()]),
  }
}

// FLEET_TABS: registered databases, the Discovered tab (market-06, fleet
// auto-discovery; an editable fleet only) and Health & readiness (ux-11).
const FLEET_TABS = [['databases', 'Databases'], ['discovered', 'Discovered'],
  ['readiness', 'Health & readiness']]

function fleetTabKeys(readOnly) {
  return FLEET_TABS.map(([key]) => key).filter(key => !readOnly || key !== 'discovered')
}

function FleetTabs({ tab, onChange, readOnly }) {
  const keys = fleetTabKeys(readOnly)
  const tabs = FLEET_TABS.filter(([key]) => keys.includes(key))
    .map(([key, label]) => ({ key, label, testId: `fleet-tab-${key}` }))
  return (
    <TabList id="fleet" label="Fleet sections" tabs={tabs} active={tab} onSelect={onChange}
      className="flex flex-wrap gap-2" data-testid="fleet-tabs"
      tabClassName="shrink-0 px-3 py-1 rounded text-sm"
      tabStyle={selected => ({
        background: selected ? 'var(--accent-solid)' : 'var(--bg-card)',
        color: selected ? '#fff' : 'var(--text-primary)',
        border: '1px solid var(--border)',
      })} />
  )
}

function FleetHelp({ readOnly }) {
  function close(event) {
    if (event.key !== 'Escape' || !event.currentTarget.open) return
    event.stopPropagation()
    event.currentTarget.open = false
    event.currentTarget.querySelector('summary').focus()
  }
  return <details className="text-sm max-w-3xl" onKeyDown={close}>
    <summary className="cursor-pointer py-1 underline" style={{ color: 'var(--accent)' }}>
      How Fleet decisions work
    </summary>
    <div className="space-y-2 py-2" data-testid="fleet-help">
      <p><strong>Effective trust</strong> is the ceiling the running database reports.
        It can differ from registered trust. A change also needs to pass its own policy checks.
        {!readOnly && ' Open Why not? on that row to see what is holding work back.'}</p>
      <p><strong>Emergency stop</strong> blocks new changes. Check progress on work already
        in flight. A connection test only checks access.</p>
      <p><strong>LLM budget</strong> shows tokens used today against the database’s token share.
        A dash or “unknown” means no verified value. Open Inspect database for health
        and collection details.</p>
    </div>
  </details>
}

function InventoryMetric({ label, value, detail }) {
  return (
    <div className="rounded-lg p-4" style={{ background: 'var(--bg-card)', border: '1px solid var(--border)' }}>
      <p className="text-xs uppercase tracking-wider" style={{ color: 'var(--text-secondary)' }}>{label}</p>
      <p className="text-xl font-semibold font-mono mt-2" style={{ color: 'var(--text-primary)' }}>{value}</p>
      <p className="text-xs mt-1" style={{ color: 'var(--text-secondary)' }}>{detail}</p>
    </div>
  )
}
