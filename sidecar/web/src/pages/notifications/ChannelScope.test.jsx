import { afterEach, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { ChannelForm } from './ChannelForm'

afterEach(() => vi.unstubAllGlobals())

function fill(id, value) {
  fireEvent.change(screen.getByTestId('add-channel-' + id), { target: { value } })
}

it('keeps a channel draft after a test failure and saves its exact reviewed scope', async () => {
  const onSaved = vi.fn()
  const fetch = vi.fn().mockResolvedValueOnce(Response.json({ code: 'test_failed',
    error: 'The test did not arrive.' }, { status: 502 }))
    .mockResolvedValueOnce(Response.json({ id: 22, test_sent: false }, { status: 201 }))
  vi.stubGlobal('fetch', fetch)
  render(<ChannelForm databases={['pay', 'shop']} onSaved={onSaved} />)
  fill('name', 'alerts')
  fill('webhook-url', 'https://hooks.slack.com/services/T/B/x')
  fireEvent.click(screen.getByLabelText('shop'))
  fireEvent.click(screen.getByRole('button', { name: 'Send test and save' }))
  fireEvent.click(await screen.findByRole('button', { name: 'Save anyway' }))
  await waitFor(() => expect(onSaved).toHaveBeenCalledTimes(1))
  const bodies = fetch.mock.calls.map(call => JSON.parse(call[1].body))
  expect(bodies[0]).toMatchObject({ databases: ['shop'], test_before_save: true })
  expect(bodies[1]).toEqual({ ...bodies[0], test_before_save: false })
})

it('keeps a missing database selected until the owner explicitly changes it', () => {
  const channel = { id: 2, name: 'billing', type: 'slack', databases: ['retired'], config: {} }
  render(<ChannelForm databases={['orders']} channel={channel} onSaved={vi.fn()} />)
  expect(screen.getByLabelText('retired')).toBeChecked()
  expect(screen.getByLabelText('All databases')).not.toBeChecked()
})
