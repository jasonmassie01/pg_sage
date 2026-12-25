import { render, screen } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { renderRoute } from '../routeRender'
import { settleView } from '../test/settleView'

const path = '/manage-databases'
const jump = (params, role = 'admin') => renderRoute(path, {
  user: { role }, route: path + '?tab=discovered&' + params,
}).node

beforeEach(() => {
  vi.stubGlobal('fetch', vi.fn(async () => new Response('', { status: 404 })))
})
afterEach(() => vi.unstubAllGlobals())

it('only requests the named visit, switching registration when a new link opens', async () => {
  const url = '/api/v1/databases/discovered?view=coverage&registration_id='
  const page = render(jump('registration_id=2147483647'))
  await settleView()
  expect(await screen.findByRole('alert')).toHaveTextContent(/registration/i)
  expect(fetch.mock.calls.map(([request]) => request)).toEqual([url + '2147483647'])
  expect(screen.getByRole('link', { name: /all visits/i })).toHaveAttribute(
    'href', '#/manage-databases?tab=discovered')
  page.rerender(jump('registration_id=18'))
  expect(await screen.findByRole('alert')).toHaveTextContent(/registration/i)
  expect(fetch.mock.calls.map(([request]) => request)).toEqual([url + '2147483647', url + '18'])
})

it.each(['registration_id=', 'registration_id=9&registration_id=9',
  'registration_id=9&registration_id=10', 'registration_id=9&tab=databases',
  'registration_id=9?db=second'])('never broadens a broken handoff %s', async params => {
  render(jump(params))
  expect(await screen.findByRole('alert')).toHaveTextContent(/invalid.+registration/i)
  expect(fetch).not.toHaveBeenCalled()
})

it.each(['operator', 'viewer'])('keeps a pinned visit private from a %s', role => {
  render(jump('registration_id=42', role))
  expect(document.body).toHaveTextContent(/access denied|permission|administrator/i)
  expect(fetch).not.toHaveBeenCalled()
})


it.each(['database=shop', 'tag=env%3Ddev', 'db=shop', 'owner=other'])(
  'rejects a second target %s on a registration link', async other => {
    render(jump('registration_id=8&' + other))
    expect(await screen.findByRole('alert')).toHaveTextContent(/invalid.+registration/i)
    expect(fetch).not.toHaveBeenCalled()
  })
