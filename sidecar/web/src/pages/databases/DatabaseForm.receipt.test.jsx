import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { DatabaseForm } from './DatabaseForm'

const saved = {
  id: 12, name: 'orders', database_name: 'app', host: 'local', port: 5432, username: 'ops',
}

afterEach(() => vi.unstubAllGlobals())

function submit(response, editing) {
  const done = vi.fn()
  const fail = vi.fn()
  const send = vi.fn().mockResolvedValue(response)
  vi.stubGlobal('fetch', send)
  const db = editing ? saved : undefined
  render(<DatabaseForm initial={saved} db={db} onSaved={done} onError={fail} />)
  fireEvent.submit(screen.getByTestId('db-form'))
  return { done, fail, send }
}

it.each([false, true])('waits for the complete receipt before closing, edit=%s', async edit => {
  const body = Promise.withResolvers()
  const json = vi.fn(() => body.promise)
  const { done, fail } = submit({ ok: true, status: edit ? 200 : 201, json }, edit)
  await waitFor(() => expect(json).toHaveBeenCalledTimes(1))
  expect(done).not.toHaveBeenCalled()
  expect(screen.getByTestId('db-save-button')).toBeDisabled()
  body.resolve(saved)
  await waitFor(() => expect(done).toHaveBeenCalledTimes(1))
  expect(fail).not.toHaveBeenCalled()
})

it.each([
  ['missing', null, false],
  ['invalid ID', { ...saved, id: 0 }, false],
  ['other alias', { ...saved, name: 'unrelated' }, false],
  ['other edit', { ...saved, id: 13 }, true],
  ['other database', { ...saved, database_name: 'other' }, true],
  ['other server', { ...saved, host: 'other' }, true],
  ['different port', { ...saved, port: 5455 }, false],
  ['malformed', 'invalid-json', false],
])('keeps the form open after a %s receipt', async (_, receipt, edit) => {
  const status = edit ? 200 : 201
  const response = new Response(receipt === 'invalid-json' ? '{' : JSON.stringify(receipt),
    { status })
  const { done, fail, send } = submit(response, edit)
  await waitFor(() => expect(fail).toHaveBeenCalledWith(expect.stringMatching(/check fleet/i)))
  expect(done).not.toHaveBeenCalled()
  expect(send).toHaveBeenCalledTimes(1)
  expect(screen.getByTestId('db-save-button')).toBeEnabled()
})
