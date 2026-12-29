import { createRoot } from 'react-dom/client'
import { UpgradePage } from '../src/pages/UpgradePage'
import '../src/index.css'

const databases = ['shop', 'peer19', 'wrong'].map(name => ({ name }))
createRoot(document.getElementById('root')).render(
  <main className="p-4 sage-content">
    <UpgradePage database="shop" databases={databases} />
  </main>
)
