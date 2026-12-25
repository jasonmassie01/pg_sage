import { fireEvent, render, screen } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { AgentsPage } from '../AgentsPage'
import {
  admin, bodiesOf, coder, frozenBot, killReport, operator, response, stubAPI,
} from './testStub'

// No real writes. Each request is captured by the stub and checked for exact scope.
const get = id => screen.getByTestId(id)
const fill = (id, value) => fireEvent.change(get(id), { target: { value } })
const kill = '/api/v1/agents/kill'
const directory = ['orders', 'billing']
const [orders] = killReport.databases
const billing = { ...orders, name: 'billing', replicas: [] }
const good = { ...killReport, verified: true, databases: [orders, billing],
  approvals_cancelled: 2 }
const agents = databases => <AgentsPage user={admin} databases={databases} />
async function start(reply) {
  const mock = stubAPI({ ['POST ' + kill]: reply })
  const view = render(agents(directory))
  await screen.findByTestId('agents-kill-open')
  await screen.findByTestId('agent-open-coder')
  fireEvent.click(get('agents-kill-open'))
  return { mock, view }
}
function confirm() {
  fill('agents-kill-reason', 'runaway agent')
  fill('agents-kill-phrase', 'KILL AGENTS')
  fireEvent.click(get('agents-kill-confirm'))
}
const report = () => screen.findByTestId('agents-kill-report')
afterEach(() => {
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

it('binds a verified report to the requested scope, lists and server time', async () => {
  const { mock } = await start(() => response(200, good))
  confirm()
  const receipt = await report()
  expect(receipt).toHaveTextContent('Kill verified everywhere')
  expect(receipt).toHaveTextContent('1 agent frozen')
  expect(receipt).toHaveTextContent('2 tokens revoked')
  expect(receipt.querySelector('time')).toHaveAttribute('datetime', good.finished_at)
  expect(get('kill-replica-replica1')).toHaveTextContent('logins blocked')
  expect(bodiesOf(mock, 'POST', kill)).toEqual([{ scope: 'all', reason: 'runaway agent' }])
})

it('distinguishes terminated runs from sessions and refuses partial containment', async () => {
  await start(() => response(200, { ...good, runs_ended: 3, runs_unconfirmed: true }))
  confirm()
  const receipt = await report()
  expect(receipt).toHaveTextContent('3 runs ended')
  expect(receipt).toHaveTextContent('Some runs could still be active')
  expect(receipt).toHaveTextContent('Kill not verified everywhere')
})

it.each([
  ['invalid run count', { runs_ended: -1 }],
  ['invalid run status', { runs_unconfirmed: null }],
  ['control error', { control_error: 'private connection details' }],
  ['missing target', { databases: [orders] }],
  ['duplicate database', { databases: [orders, orders, billing] }],
  ['conflicting result', { databases: [orders, { ...billing, verified: false }] }],
  ['malformed replica list', { databases: [orders, { ...billing, replicas: {} }] }],
  ['missing replica evidence', { databases: [orders, { ...billing, replicas: [null] }] }],
  ['contradictory replica', { databases: [orders, { ...billing,
    replicas: [{ ...orders.replicas[0], logins_blocked: false }] }] }],
  ['unknown standby', { databases: [orders, { ...billing,
    replicas: [{ ...orders.replicas[0], configured: false, verified: false }] }] }],
  ['wrong scope', { scope: 'principal', id: coder.id }],
  ['missing principal counts', { principals: null }],
  ['no completion time', { finished_at: null }],
  ['unknown verification', { verified: 'yes' }],
  ['bad summary', { tokens_revoked: -1 }],
  ['no rows', { databases: [] }],
  ['bad list', { databases: 'orders' }],
  ['empty reply', null],
])('never confirms a kill on %s', async (_, patch) => {
  const { mock } = await start(() => response(200, patch ? { ...good, ...patch } : null))
  confirm()
  const receipt = await report()
  expect(receipt).toHaveTextContent(/not verified|unconfirmed/i)
  expect(receipt).toHaveTextContent(/check|inspect/i)
  expect(receipt).not.toHaveTextContent(/kill verified everywhere|agent[s]? frozen|private/i)
  expect(bodiesOf(mock, 'POST', kill)).toHaveLength(1)
})

it('retains diagnostic evidence when the database steps pass but the control step fails',
  async () => {
    await start(() => response(200, { ...good, control_error: 'token revoke failed' }))
    confirm()
    const receipt = await report()
    expect(receipt).toHaveTextContent(/control database/i)
    expect(receipt).toHaveTextContent(/token/i)
    expect(get('kill-db-orders')).toHaveTextContent('2 roles disabled')
    expect(receipt).not.toHaveTextContent(/2 tokens revoked/i)
  })

it('keeps a scoped database kill distinct from global token revocation', async () => {
  const { mock } = await start(() => response(200, { ...good, scope: 'database',
    id: 'orders', databases: [{ ...orders, roles_disabled: 0 }], principals: [],
    approvals_cancelled: 1, tokens_revoked: 0 }))
  fill('agents-kill-scope', 'database')
  fill('agents-kill-database', 'orders')
  expect(get('agents-kill-dialog')).toHaveTextContent(/tokens stay valid/i)
  expect(get('agents-kill-dialog')).not.toHaveTextContent(/tokens are revoked/i)
  confirm()
  const receipt = await report()
  expect(receipt).toHaveTextContent(/verified on orders/i)
  expect(receipt).not.toHaveTextContent(/everywhere|agents frozen/i)
  expect(bodiesOf(mock, 'POST', kill)).toEqual([{ scope: 'database', id: 'orders',
    reason: 'runaway agent' }])
})

it('binds one verified kill to the exact principal and clears an open stale drawer', async () => {
  const mock = stubAPI({ ['POST ' + kill]: () => response(200, { ...good,
    scope: 'principal', id: coder.id, principals: [coder.id] }) })
  render(agents(directory))
  fireEvent.click(await screen.findByTestId('agent-open-coder'))
  await screen.findByTestId('agent-detail-status')
  fireEvent.click(get('agents-kill-open'))
  fill('agents-kill-scope', 'principal')
  fill('agents-kill-agent', coder.id)
  confirm()
  const receipt = await report()
  expect(receipt).toHaveTextContent('Kill verified for ' + coder.id)
  expect(receipt).not.toHaveTextContent('everywhere')
  expect(screen.queryByTestId('agent-detail')).toBeNull()
  expect(bodiesOf(mock, 'POST', kill)).toEqual([{ scope: 'principal', id: coder.id,
    reason: 'runaway agent' }])
})

it('does not present another principal as the requested one', async () => {
  const { mock } = await start(() => response(200, { ...good, scope: 'principal',
    id: frozenBot.id, principals: [frozenBot.id] }))
  fill('agents-kill-scope', 'principal')
  fill('agents-kill-agent', coder.id)
  confirm()
  expect(await report()).toHaveTextContent(/unconfirmed|not verified/i)
  expect(bodiesOf(mock, 'POST', kill)).toEqual([{ scope: 'principal', id: coder.id,
    reason: 'runaway agent' }])
})

it('does not silently widen or submit a database selection that disappears', async () => {
  const { mock, view } = await start(() => response(200, good))
  fill('agents-kill-scope', 'database')
  fill('agents-kill-database', 'billing')
  fill('agents-kill-reason', 'drill')
  fill('agents-kill-phrase', 'KILL AGENTS')
  expect(get('agents-kill-confirm')).toBeEnabled()
  view.rerender(agents(['orders']))
  expect(get('agents-kill-confirm')).toBeDisabled()
  fireEvent.click(get('agents-kill-confirm'))
  expect(bodiesOf(mock, 'POST', kill)).toEqual([])
})

it('removes a previous success before an ambiguous request and offers a read-only next step',
  async () => {
    let offline = false
    const { mock } = await start(() => {
      if (offline) throw new TypeError('private connection details')
      return response(200, good)
    })
    confirm()
    expect(await report()).toHaveTextContent('Kill verified everywhere')
    offline = true
    fireEvent.click(await screen.findByTestId('agents-kill-open'))
    confirm()
    await screen.findByTestId('agents-kill-error')
    expect(get('agents-page')).not.toHaveTextContent(/kill verified everywhere|private/i)
    expect(get('agents-kill-dialog')).toHaveTextContent(/check.+before/i)
    fireEvent.click(get('agents-kill-cancel'))
    fireEvent.click(screen.getByRole('button', { name: 'Refresh agent status' }))
    await screen.findByTestId('agents-kill-open')
    expect(bodiesOf(mock, 'POST', kill)).toHaveLength(2)
  })

it('shows a one-agent freeze verification failure even after a fresh status says frozen',
  async () => {
    let agent = coder
    const route = '/api/v1/agents/' + coder.id
    const mock = stubAPI({
      ['GET ' + route]: () => response(200, agent),
      ['POST ' + route + '/freeze']: () => {
        agent = { ...coder, status: 'frozen' }
        return response(200, { ...killReport, scope: 'principal', id: coder.id })
      },
    })
    render(<AgentsPage user={operator} databases={directory} />)
    fireEvent.click(await screen.findByTestId('agent-open-coder'))
    await screen.findByTestId('agent-freeze')
    fill('agent-freeze-reason', 'incident')
    fireEvent.click(get('agent-freeze'))
    await screen.findByTestId('agent-unfreeze-note')
    expect(get('agent-detail-status')).toHaveTextContent('frozen')
    expect(get('agent-detail')).toHaveTextContent(/not verified|unconfirmed/i)
    expect(screen.queryByTestId('agent-unfreeze')).toBeNull()
    expect(bodiesOf(mock, 'POST', route + '/freeze')).toEqual([{ reason: 'incident' }])
  })
