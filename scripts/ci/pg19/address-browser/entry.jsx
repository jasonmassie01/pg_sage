import { useEffect, useState } from 'react'
import { createRoot } from 'react-dom/client'
import { getRoute, savedNavigation } from '../src/App.address-lab'
import { resolveSelectedDB } from '../src/lib/selectedDatabase'
import { renderRoute } from '../src/routeRender'
import { routeParam } from '../src/routes'
import '../src/index.css'

const databases = ['shop', 'West_2.db-7', 'twins', 'twins'].map((name, index) => ({
  name, registration_key: 'sample-' + index,
}))
const fleetData = { databases }
const shop = '#/advanced/upgrade/history?database=shop&method=logical&target_database='

function SavedAddresses() {
  const [route, setRoute] = useState(getRoute)
  useEffect(() => {
    const update = () => setRoute(getRoute())
    window.addEventListener('hashchange', update)
    return () => window.removeEventListener('hashchange', update)
  }, [])
  const database = resolveSelectedDB(routeParam(route, 'database'), databases)
  // The old shell only offered openSavedUpgrade. Never simulate the repair here.
  const navigation = savedNavigation
    ? savedNavigation(setRoute)
    : { openSavedUpgrade: link => window.location.replace(link) }
  const view = renderRoute(route.split('?')[0], {
    route, database, databases, databaseInventory: databases, ...navigation,
    fleetData, fleetLoading: false, fleetQuery: { data: fleetData, loading: false },
    selectedDatabase: databases.find(row => row.name === database) ?? null,
  })
  return <main className="p-4 sage-content" data-route={route}>
    <nav>
      <a href={shop + 'absent'}>Shop missing</a>{' '}
      <a href={shop + 'twins'}>Shop duplicate</a>
    </nav>
    {view.node}
  </main>
}

createRoot(document.getElementById('root')).render(<SavedAddresses />)
