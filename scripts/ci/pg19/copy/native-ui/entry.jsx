import { createElement } from 'react'
import { createRoot } from 'react-dom/client'
import { resolveSelectedDB } from '../src/lib/selectedDatabase'
import { renderRoute } from '../src/routeRender'
import { canonicalRoute, routeParam } from '../src/routes'
import '../src/index.css'

const root = createRoot(document.getElementById('root'))
const databases = ['shop', 'peer19', 'wrong'].map(name => ({ name }))
const fleetData = { databases }
const routes = new Set(['/advanced/upgrade', '/advanced/upgrade/history'])

// Match the App's linked database resolution for a fresh picker and a fixed inventory.
function mount() {
  const route = canonicalRoute(window.location.hash)
  const path = route.split('?')[0]
  if (!routes.has(path)) throw new Error('Unexpected native trial route')
  const linked = routeParam(route, 'database')
  const known = databases.some(db => db.name === linked)
  const database = resolveSelectedDB(known ? linked : 'all', databases)
  const selectedDatabase = databases.find(db => db.name === database) ?? null
  const { node } = renderRoute(path, {
    route, database, selectedDatabase, databases, databaseInventory: databases,
    fleetData, fleetQuery: { data: fleetData, loading: false }, fleetLoading: false,
    openSavedUpgrade: link => window.location.replace(link),
  })
  root.render(createElement('main', { className: 'p-4 sage-content' }, node))
}

window.addEventListener('hashchange', mount)
mount()
