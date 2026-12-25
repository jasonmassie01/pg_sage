import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { describe, expect, it, vi, beforeEach } from 'vitest'
import { isMaskedSecret, SettingsPage } from './SettingsPage'
import { useAPI } from '../hooks/useAPI'
import { ToastProvider } from '../components/Toast'
import { answerConfirm } from '../test/confirmDialog'

const refetch = vi.fn()
let configReadOnly = false
let configMode = 'fleet'
let configError = null
let configLoading = false
let configMasked = []

vi.mock('../hooks/useAPI', () => ({
  useAPI: vi.fn(url => {
    if (url?.includes('/shadow-decisions')) {
      return {
        data: {
          databases: [{
            database: 'prod',
            summary: [{ family: 'tuning', class: 'index_create', total: 1, pending: 1,
              correct: 0, incorrect: 0, counted: 0, potential_minutes: 0 }],
            decisions: [],
          }],
        },
        loading: false,
        error: null,
        refetch,
      }
    }
    return {
      data: {
        config: {
		  'retention.snapshots_days': { value: '14', source: 'override' },
          'retention.findings_days': { value: '60', source: 'yaml' },
          'retention.actions_days': { value: '180', source: 'yaml' },
          'retention.explains_days': { value: '30', source: 'yaml' },
		  'trust.level': { value: 'observation', source: 'yaml' },
		  execution_mode: { value: 'approval', source: 'db_override' },
        },
        mode: configMode,
        databases: 3,
        desired_generation: 7,
        // A supervised deployment: the restart tests click Restart now.
        restart_supported: true,
        masked_by_override: configMasked,
        read_only: configReadOnly,
        write_guidance: configReadOnly ? 'edit the YAML file' : undefined,
      },
      loading: configLoading,
      error: configError,
      refetch,
    }
  }),
}))

describe('isMaskedSecret', () => {
  it('detects config API secret masks', () => {
    expect(isMaskedSecret('****')).toBe(true)
    expect(isMaskedSecret('********1234')).toBe(true)
  })

  it('does not treat unmasked values as masked secrets', () => {
    expect(isMaskedSecret('sk-real-secret')).toBe(false)
    expect(isMaskedSecret('')).toBe(false)
  })
})

describe('SettingsPage', () => {
  beforeEach(() => {
    refetch.mockClear()
    vi.mocked(useAPI).mockClear()
    configReadOnly = false
    configMode = 'fleet'
    configError = null
    configLoading = false
    configMasked = []
    globalThis.fetch = vi.fn().mockResolvedValue({
      ok: true,
      json: async () => ({ status: 'updated' }),
    })
    localStorage.setItem('pg_sage_settings_mode', 'advanced')
  })

  it('does not render the shadow report over advanced setting tabs', () => {
    render(<SettingsPage database="all" />)

    fireEvent.click(screen.getByTestId('settings-tab-retention'))

    expect(screen.getByText('Snapshots (days)')).toBeInTheDocument()
    expect(screen.getByTestId('setting-retention.snapshots_days'))
      .toHaveValue(14)
    expect(screen.queryByTestId('shadow-mode-report')).not.toBeInTheDocument()
  })

  // ux-06b moved the shadow ledger to the Autonomy page (AutonomyHub.test).
  it('no longer shows the shadow report on the general settings tab', () => {
    render(<SettingsPage database="all" />)

    expect(screen.getByTestId('settings-tab-general')).toBeInTheDocument()
    expect(screen.queryByTestId('shadow-mode-report')).not.toBeInTheDocument()
  })

  it('renders YAML fleet configuration as readable but not editable', () => {
    configReadOnly = true
    render(<SettingsPage database="all" />)

    fireEvent.click(screen.getByTestId('settings-tab-retention'))

    expect(screen.getByTestId('settings-read-only')).toHaveTextContent(
      /edit the YAML file/i
    )
    expect(screen.getByTestId('setting-retention.snapshots_days'))
      .toBeDisabled()
    expect(screen.queryByTestId('settings-save')).not.toBeInTheDocument()
  })

  it.each([undefined, null, 0])('shows instance settings for a standalone database without a managed ID (%s)', databaseId => {
    configMode = 'standalone'
    render(<SettingsPage database="pg_sage" databaseId={databaseId} />)

    expect(useAPI).toHaveBeenCalledWith('/api/v1/config/global', 0)
    expect(screen.getByTestId('settings-scope')).toHaveTextContent(
      'Instance settings for pg_sage (standalone)'
    )
    expect(screen.getByTestId('settings-standalone-scope')).toHaveTextContent(
      'a managed database registration is not required'
    )
    expect(screen.queryByText(/not available/)).not.toBeInTheDocument()
    fireEvent.click(screen.getByTestId('settings-tab-retention'))
    expect(screen.getByTestId('setting-retention.snapshots_days')).toHaveValue(14)
  })

  it('writes standalone instance settings to the global endpoint with generation protection', async () => {
    configMode = 'standalone'
    render(<SettingsPage database="pg_sage" />)
    fireEvent.click(screen.getByTestId('settings-tab-retention'))
    fireEvent.change(screen.getByTestId('setting-retention.snapshots_days'), {
      target: { value: '21' },
    })
    fireEvent.click(screen.getByTestId('settings-save'))
    fireEvent.click(screen.getByTestId('config-diff-confirm'))

    await waitFor(() => expect(globalThis.fetch).toHaveBeenCalledWith(
      '/api/v1/config/global', expect.objectContaining({ method: 'PUT' })
    ))
    const [, options] = globalThis.fetch.mock.calls.find(([, init]) => init.method === 'PUT')
    expect(JSON.parse(options.body)).toMatchObject({
      'retention.snapshots_days': '21', expected_generation: 7,
    })
  })

  it('does not treat an unavailable fleet database as global configuration', () => {
    render(<SettingsPage database="missing-fleet-db" />)
    expect(useAPI).toHaveBeenCalledWith('/api/v1/config/global', 0)
    expect(screen.getByText('Selected database "missing-fleet-db" is not available')).toBeInTheDocument()
    expect(screen.queryByTestId('settings-scope')).not.toBeInTheDocument()
    expect(screen.queryByTestId('settings-save')).not.toBeInTheDocument()
    expect(globalThis.fetch).not.toHaveBeenCalled()
  })

  it('shows the configuration fetch failure instead of claiming the database is missing', () => {
    configError = '503 Service Unavailable'
    render(<SettingsPage database="pg_sage" />)
    expect(screen.getByText(configError)).toBeInTheDocument()
    expect(screen.queryByText(/Selected database/)).not.toBeInTheDocument()
  })

  it('waits for deployment mode before deciding the selected database is missing', () => {
    configLoading = true
    render(<SettingsPage database="pg_sage" />)
    expect(screen.queryByText(/Selected database/)).not.toBeInTheDocument()
    expect(screen.queryByTestId('settings-scope')).not.toBeInTheDocument()
  })

  it('retains the server read-only policy for standalone instance settings', () => {
    configMode = 'standalone'
    configReadOnly = true
    render(<SettingsPage database="pg_sage" />)
    fireEvent.click(screen.getByTestId('settings-tab-retention'))
    expect(screen.getByTestId('setting-retention.snapshots_days')).toBeDisabled()
    expect(screen.queryByTestId('settings-save')).not.toBeInTheDocument()
  })

  // config-02b: an out-of-range value is refused before the PUT, with the
  // same message the API would return.
  it('refuses an out-of-range value before sending the PUT', () => {
    render(<SettingsPage database="all" />)
    fireEvent.click(screen.getByTestId('settings-tab-retention'))
    fireEvent.change(screen.getByTestId('setting-retention.snapshots_days'), {
      target: { value: '0' },
    })
    fireEvent.click(screen.getByTestId('settings-save'))

    expect(screen.getByTestId('settings-feedback')).toHaveTextContent(
      'retention.snapshots_days must be 1-1073741824, got 0')
    expect(screen.queryByTestId('config-diff-confirm')).not.toBeInTheDocument()
    expect(globalThis.fetch).not.toHaveBeenCalled()
  })

  it('sends the desired generation with global config writes', async () => {
    render(<SettingsPage database="all" />)
    fireEvent.click(screen.getByTestId('settings-tab-retention'))
    fireEvent.change(screen.getByTestId('setting-retention.snapshots_days'), {
      target: { value: '21' },
    })
    fireEvent.click(screen.getByTestId('settings-save'))
    fireEvent.click(screen.getByTestId('config-diff-confirm'))

    await waitFor(() => expect(globalThis.fetch).toHaveBeenCalled())
    const [, options] = globalThis.fetch.mock.calls[0]
    expect(JSON.parse(options.body)).toMatchObject({
      'retention.snapshots_days': '21',
      expected_generation: 7,
    })
  })

  it('sends the desired generation with database config writes', async () => {
	  render(<SettingsPage database="orders" databaseId={12} />)
	  fireEvent.click(screen.getByTestId('settings-tab-trust-safety'))
	  fireEvent.change(screen.getByTestId('setting-execution_mode'), {
	    target: { value: 'manual' },
	  })
	  fireEvent.click(screen.getByTestId('settings-save'))
	  fireEvent.click(screen.getByTestId('config-diff-confirm'))

	  await waitFor(() => expect(globalThis.fetch).toHaveBeenCalled())
	  const [url, options] = globalThis.fetch.mock.calls[0]
	  expect(url).toBe('/api/v1/config/databases/12')
	  expect(JSON.parse(options.body)).toMatchObject({
	    execution_mode: 'manual',
	    expected_generation: 7,
	  })
	})

	it('refetches after a generation conflict', async () => {
	  globalThis.fetch.mockResolvedValueOnce({
	    ok: false,
	    status: 409,
	    json: async () => ({ error: 'config generation conflict' }),
	  })
	  render(<SettingsPage database="all" />)
	  fireEvent.click(screen.getByTestId('settings-tab-retention'))
	  fireEvent.change(screen.getByTestId('setting-retention.snapshots_days'), {
	    target: { value: '21' },
	  })
	  fireEvent.click(screen.getByTestId('settings-save'))
	  fireEvent.click(screen.getByTestId('config-diff-confirm'))

	  await waitFor(() => expect(refetch).toHaveBeenCalled())
	})

	it('shows restart-pending fields returned by the server', async () => {
	  globalThis.fetch.mockResolvedValueOnce({
	    ok: true,
	    status: 200,
	    json: async () => ({
	      status: 'updated',
	      pending_restart: ['retention.snapshots_days'],
	    }),
	  })
	  render(<SettingsPage database="all" />)
	  fireEvent.click(screen.getByTestId('settings-tab-retention'))
	  fireEvent.change(screen.getByTestId('setting-retention.snapshots_days'), {
	    target: { value: '21' },
	  })
	  fireEvent.click(screen.getByTestId('settings-save'))
	  fireEvent.click(screen.getByTestId('config-diff-confirm'))

	  await waitFor(() => expect(screen.getByText(
	    /pending restart.*retention\.snapshots_days/i
	  )).toBeInTheDocument())
	})

	it('shows restart-pending fields returned by reset', async () => {
	  globalThis.fetch.mockResolvedValueOnce({
	    ok: true,
	    status: 200,
	    json: async () => ({
	      status: 'deleted',
	      pending_restart: ['retention.snapshots_days'],
	    }),
	  })
	  render(<SettingsPage database="all" />)
	  fireEvent.click(screen.getByTestId('settings-tab-retention'))
	  fireEvent.click(screen.getByTestId('reset-retention.snapshots_days'))

	  await waitFor(() => expect(screen.getByText(
	    /pending restart.*retention\.snapshots_days/i
	  )).toBeInTheDocument())
	})
})

// G9-B03: the restart POST must carry Content-Type: application/json or
// requireJSONMiddleware rejects it with 415.
describe('SettingsPage restart', () => {
  it('sends Content-Type application/json', async () => {
    localStorage.setItem('pg_sage_settings_mode', 'advanced')
    const fetchMock = vi.fn().mockResolvedValue({
      ok: true, status: 202, json: async () => ({ status: 'restarting' }),
    })
    globalThis.fetch = fetchMock
    render(<SettingsPage database="all" />)
    fireEvent.click(screen.getByTestId('settings-restart-btn'))
    expect(fetchMock.mock.calls.some(c => c[0] === '/api/v1/restart')).toBe(false)
    expect(await answerConfirm()).toBe('Restart the pg_sage sidecar now?')
    await waitFor(() => expect(fetchMock).toHaveBeenCalledWith(
      '/api/v1/restart', expect.anything()))
    const init = fetchMock.mock.calls.find(c => c[0] === '/api/v1/restart')[1]
    expect(init.method).toBe('POST')
    expect(init.headers['Content-Type']).toBe('application/json')
  })
})

// G9-B11: trust.tier3_high_risk has no runtime reader.
// G9-B13: emergency controls state their scope.
describe('SettingsPage trust and emergency controls', () => {
  beforeEach(() => {
    configMasked = []
  })

  it('badges a trust level whose file value an override masks (config-03)', () => {
    configMasked = [{
      key: 'trust.level', file_value: 'observation', override_value: 'autonomous',
      effective_value: 'observation', updated_by: 7, updated_at: '2026-11-10T08:30:00Z',
    }]
    render(<SettingsPage database="all" />)
    fireEvent.click(screen.getByTestId('settings-tab-trust-safety'))
    expect(screen.getAllByText('masked')).toHaveLength(1)
    expect(screen.getAllByText('file/default').length).toBeGreaterThan(0)
  })

  it('shows no masked badge when nothing is masked', () => {
    render(<SettingsPage database="all" />)
    fireEvent.click(screen.getByTestId('settings-tab-trust-safety'))
    expect(screen.queryByText('masked')).toBeNull()
  })

  it('does not offer the unused Tier 3 High Risk toggle', () => {
    localStorage.setItem('pg_sage_settings_mode', 'advanced')
    render(<SettingsPage database="all" />)
    fireEvent.click(screen.getByTestId('settings-tab-trust-safety'))
    expect(screen.queryByText('Tier 3: High Risk')).toBeNull()
    expect(screen.getByText('Tier 3: Safe')).toBeInTheDocument()
  })

  it('labels the emergency stop scope', () => {
    localStorage.setItem('pg_sage_settings_mode', 'advanced')
    render(<SettingsPage database="prod" databaseId={12} />)
    expect(screen.getByTestId('emergency-scope'))
      .toHaveTextContent('prod')
  })

  // dashboard-05 review: error toasts now stay until dismissed, but this
  // hint fires on every keystroke into a field the database scope cannot
  // override, so it must still clear itself instead of piling up.
  it('clears the per-database guard hint after 4 s', () => {
    localStorage.setItem('pg_sage_settings_mode', 'advanced')
    vi.useFakeTimers()
    try {
      render(
        <ToastProvider>
          <SettingsPage database="orders" databaseId={12} />
        </ToastProvider>,
      )
      fireEvent.click(screen.getByTestId('settings-tab-retention'))
      const field = screen.getByTestId('setting-retention.snapshots_days')
      fireEvent.change(field, { target: { value: '21' } })
      fireEvent.change(field, { target: { value: '22' } })
      const shown = screen.getAllByTestId('toast')
      expect(shown).toHaveLength(2)
      expect(shown[0]).toHaveTextContent('Choose All databases to change this setting.')
      act(() => { vi.advanceTimersByTime(3999) })
      expect(screen.getAllByTestId('toast')).toHaveLength(2)
      act(() => { vi.advanceTimersByTime(1) })
      expect(screen.queryAllByTestId('toast')).toHaveLength(0)
    } finally {
      vi.useRealTimers()
    }
  })
})

// config-07: only the LLM connection, YAML fleet databases and trust.level
// change without a restart; the banner must not promise any other rebuild.
describe('SettingsPage lifecycle banner', () => {
  it('names the live owners and no collector or alerting rebuild', () => {
    localStorage.setItem('pg_sage_settings_mode', 'advanced')
    render(<SettingsPage database="all" />)
    const banner = screen.getByTestId('settings-lifecycle-banner')
    expect(banner.textContent).toMatch(/LLM connection/)
    expect(banner.textContent).toMatch(/fleet databases/)
    expect(banner.textContent).toMatch(/trust\.level/)
    expect(banner.textContent).toMatch(/pending restart/i)
    expect(banner.textContent).not.toMatch(/collector|alerting|analyzer|briefing/i)
    expect(banner.textContent).not.toMatch(/Reconfigured owners/)
  })
})
