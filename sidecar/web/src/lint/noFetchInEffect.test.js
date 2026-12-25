import { readdirSync, readFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import { dirname, join, relative } from 'node:path'
import { fileURLToPath } from 'node:url'
import { expect, it } from 'vitest'

// UI-07. New reads use useAPI so that a database switch invalidates old results.
// This is a per-file check. Remove a path when its last manual read is migrated.
const existing = [
  'components/ConfigDiff.jsx',
  'components/WhyNotPanel.jsx',
  'pages/LoginPage.jsx',
  'pages/MCPTokensPage.jsx',
  'pages/ProfilePage.jsx',
  'pages/UsersPage.jsx',
  'pages/agents/AgentDetail.jsx',
  'pages/agents/AgentIdentities.jsx',
  'pages/agents/AgentTokens.jsx',
  'pages/agents/useAgentRead.js',
  'pages/ask/useAskSession.js',
  'pages/database/EvidencePacks.jsx',
  'pages/databases/FleetFindings.jsx',
  'pages/databases/LeaderBadge.jsx',
  'pages/databases/useDiscovery.js',
  'pages/inbox/useInboxUndo.js',
  'pages/mcptokens/ExternalAgentRequests.jsx',
  'pages/mcptokens/useOwners.js',
  'pages/notifications/ChatIdentities.jsx',
  'pages/notifications/WeeklyLine.jsx',
  'pages/settings/PolicySets.jsx',
  'pages/trust/ModelLift.jsx',
  'pages/trust/TuningCalibration.jsx',
  'pages/users/UserDatabaseGrants.jsx',
]

const root = join(dirname(fileURLToPath(import.meta.url)), '..')
const espree = createRequire(import.meta.url)('espree')
const parse = { ecmaVersion: 'latest', sourceType: 'module', ecmaFeatures: { jsx: true } }

function sources(dir) {
  return readdirSync(dir, { withFileTypes: true }).flatMap(entry => {
    const path = join(dir, entry.name)
    const name = relative(root, path).replaceAll('\\', '/')
    if (['hooks', 'lib', 'App.jsx', 'test'].includes(name)) return []
    if (entry.isDirectory()) return sources(path)
    return /\.jsx?$/.test(name) && !name.includes('.test.') ? [name] : []
  })
}

function callsRead(node) {
  if (!node || typeof node !== 'object') return false
  if (node.type === 'CallExpression') {
    const name = node.callee.name || node.callee.property?.name
    if (name === 'fetch' || name === 'apiGet') return true
  }
  return Object.values(node).some(callsRead)
}

function manualRead(source) {
  if (!source.includes('useEffect')) return false
  const ast = espree.parse(source, parse)
  const imports = ast.body.filter(n => n.type === 'ImportDeclaration')
  if (!imports.some(n => n.specifiers.some(s => s.imported?.name === 'useEffect'))) {
    return false
  }
  return callsRead(ast) || imports.some(n => /Api(?:\.js)?$/.test(n.source.value) &&
    n.specifiers.some(s => /^(?:get|list|load|fetch|read|query|oauthIssuers)(?:[A-Z]|$)/
      .test(s.imported?.name)))
}

it('keeps manual reads out of new effects', () => {
  const files = sources(root)
  expect(files).toContain('pages/agents/AgentGrants.jsx')
  const hits = files.filter(name => manualRead(readFileSync(join(root, name), 'utf8')))
  expect(hits.sort()).toEqual(existing)
}, 30000)

it('detects direct reads and imported reads even under an alias', () => {
  const effect = "import { useEffect as mount } from 'react'; "
  expect(manualRead(effect + "mount(() => fetch('/db'), [])")).toBe(true)
  expect(manualRead(effect + "apiGet('/db')")).toBe(true)
  expect(manualRead(effect + "import { listGrants as rows } from './agentsApi.js'")).toBe(true)
  expect(manualRead(effect + "import { postChanges } from './agentsApi'")).toBe(false)
  expect(manualRead(effect + "// fetch('/db')")).toBe(false)
  expect(manualRead("fetch('/db')")).toBe(false)
  expect(manualRead('')).toBe(false)
})
