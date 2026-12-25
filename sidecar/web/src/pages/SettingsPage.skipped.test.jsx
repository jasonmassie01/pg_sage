import { act, fireEvent, render, screen } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { SettingsPage } from './SettingsPage'

// RUN-01: no page offers the alerting switch or its channels any more, and a
// saved setting that pg_sage ignores is named at the top of Settings.

let config
vi.mock('../hooks/useAPI', () => ({
  useAPI: vi.fn(url => ({ loading: false, error: null, refetch: vi.fn(),
    data: url?.startsWith('/api/v1/config') ? config : null })),
}))

const reason = 'Alerts: no channel is chosen, so nothing would be sent.'
const field = (value, source = 'default') => ({ value, source })

beforeEach(() => {
  localStorage.clear()
  config = { mode: 'standalone', databases: 1, desired_generation: 7, skipped: [], config: {
    'alerting.enabled': field(false, 'override'), 'alerting.cooldown_minutes': field(15),
    'alerting.quiet_hours_start': field(''), 'alerting.quiet_hours_end': field('') } }
  globalThis.fetch = vi.fn(async () => Response.json({ status: 'deleted' }))
})

describe('where messages are set up', () => {
  it.each([['simple', 'ai-alerts'], ['advanced', 'alerting']])(
    'the %s page has a line with a link and no switch', (mode, tab) => {
      localStorage.setItem('pg_sage_settings_mode', mode)
      render(<SettingsPage database="all" />)
      fireEvent.click(screen.getByTestId('settings-tab-' + tab))
      for (const key of ['enabled', 'slack_webhook_url', 'pagerduty_routing_key',
        'check_interval_seconds']) {
        expect(screen.queryByTestId('setting-alerting.' + key)).toBeNull()
      }
      const link = screen.getByRole('link', { name: 'Notifications' })
      expect(link).toHaveAttribute('href', '#/notifications')
      expect(link.parentElement).toHaveTextContent('Messages are set up under Notifications.')
      const kept = mode === 'advanced' ? 3 : 0
      expect(screen.queryAllByTestId(/^setting-alerting\./)).toHaveLength(kept)
    })
})

describe('ignored saved settings', () => {
  it('says nothing when none is ignored, also to an older server', () => {
    const { rerender } = render(<SettingsPage database="all" />)
    expect(screen.queryByTestId('settings-skipped')).toBeNull()
    delete config.skipped
    rerender(<SettingsPage database="all" />)
    expect(screen.queryByTestId('settings-skipped')).toBeNull()
  })

  it('names one with its reason and removes it on request', async () => {
    config.skipped = [{ group: 'alerting', reason, keys: ['alerting.enabled'] }]
    render(<SettingsPage database="all" />)
    const line = screen.getByTestId('settings-skipped')
    expect(line).toHaveTextContent('pg_sage ignores one saved setting')
    expect(line).toHaveTextContent(reason)
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: 'Remove alerting.enabled' }))
    })
    expect(fetch).toHaveBeenCalledOnce()
    const [url, init] = fetch.mock.calls[0]
    expect(init.method).toBe('DELETE')
    expect(url).toBe('/api/v1/config/global/alerting.enabled?expected_generation=7')
  })

  it('counts several and offers no removal where nothing can be written', () => {
    config.read_only = true
    config.skipped = [{ group: 'alerting', reason, keys: ['alerting.enabled', 'alerting.x'] },
      { group: 'clone', reason: 'clone.dle_endpoint is required', keys: ['clone.provider'] }]
    render(<SettingsPage database="all" />)
    const line = screen.getByTestId('settings-skipped')
    expect(line).toHaveTextContent('pg_sage ignores 3 saved settings')
    expect(line).toHaveTextContent('clone.dle_endpoint is required')
    expect(screen.queryByRole('button', { name: /^Remove/ })).toBeNull()
  })
})
