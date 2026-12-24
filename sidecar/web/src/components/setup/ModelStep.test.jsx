import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { ModelStep } from './ModelStep'
import { stubFetch } from '../../test/fetchStub'

// ux-04b step 2: the Settings model fields (endpoint, model, key), saved
// through the config PUT with the generation it read, then tested through
// POST /api/v1/llm/test with the result beside the field.
// Race a second admin and a delayed response. The probe never reaches a provider here.

afterEach(() => vi.unstubAllGlobals())

const CONFIG = '/api/v1/config/global'
const TEST = 'POST /api/v1/llm/test'
const receipt = { status: 'updated', desired_generation: 8, active_generation: 8,
  pending_restart: [] }

function config({ key = '', readOnly = false, enabled = 'true' } = {}) {
  return {
    mode: 'standalone', desired_generation: 7, active_generation: 7,
    ...(readOnly ? { read_only: true } : {}),
    config: {
      'llm.enabled': { value: enabled, source: 'default' },
      'llm.endpoint': { value: 'https://llm.example/v1', source: 'yaml' },
      'llm.model': { value: 'model-a', source: 'yaml' },
      'llm.api_key': { value: key, source: key ? 'yaml' : 'default' },
    },
  }
}

function renderStep(routes, props = {}) {
  const fetchFn = stubFetch({ [`GET ${CONFIG}`]: { json: config() }, ...routes })
  const handlers = { onDone: vi.fn(), onSkip: vi.fn() }
  const view = render(<ModelStep database="app" {...handlers} {...props} />)
  return { fetchFn, ...handlers, unmount: view.unmount }
}

const keyField = () => screen.getByTestId('setup-llm-key')
const testBtn = () => screen.getByTestId('setup-llm-test')
const result = () => screen.getByTestId('setup-llm-result')
const type = (el, value) => fireEvent.change(el, { target: { value } })
const calls = (fetchFn, method, url) => fetchFn.mock.calls.filter(
  ([u, init]) => u.split('?')[0] === url && (init?.method || 'GET') === method)

describe('ModelStep', () => {
  // The demo and other model-free installs set llm.enabled: false; the step
  // must not claim the features are on (RC8 walkthrough).
  it('says the LLM features are off when llm.enabled is false', async () => {
    renderStep({ [`GET ${CONFIG}`]: { json: config({ enabled: 'false' }) } })
    expect(await screen.findByTestId('setup-llm-intro')).toHaveTextContent(
      'LLM features (explanations, briefings, Ask) are off in this configuration.')
    expect(screen.getByTestId('setup-llm-intro')).not.toHaveTextContent('on by default')
  })

  it('says the LLM features are on by default and need a model otherwise', async () => {
    renderStep()
    await waitFor(() => expect(screen.getByTestId('setup-llm-intro')).toHaveTextContent(
      'LLM features (explanations, briefings, Ask) are on by default and need a model.'))
  })

  it('saves the fields with the read generation, tests the model and finishes', async () => {
    const { fetchFn, onDone } = renderStep({
      [`PUT ${CONFIG}`]: { json: receipt },
      [TEST]: { json: { class: 'ok', latency_ms: 420, model: 'model-b' } },
    })
    await waitFor(() => expect(screen.getByTestId('setup-llm-endpoint'))
      .toHaveValue('https://llm.example/v1'))
    expect(keyField()).toHaveAttribute('type', 'password')
    type(screen.getByTestId('setup-llm-model'), 'model-b')
    type(keyField(), 'sk-test-123')
    fireEvent.click(testBtn())
    await waitFor(() => expect(result()).toHaveTextContent('answered in 420 ms'))
    const [put] = calls(fetchFn, 'PUT', CONFIG)
    expect(JSON.parse(put[1].body)).toEqual({
      'llm.enabled': true, 'llm.endpoint': 'https://llm.example/v1', 'llm.model': 'model-b',
      'llm.api_key': 'sk-test-123', expected_generation: 7,
    })
    expect(calls(fetchFn, 'POST', '/api/v1/llm/test')).toHaveLength(1)
    expect(onDone).toHaveBeenCalledWith('model')
  })

  it('a key of only spaces disables Test, even when a key is stored', async () => {
    const { fetchFn } = renderStep({ [`GET ${CONFIG}`]: { json: config({ key: 'sk-***' }) } })
    await waitFor(() => expect(testBtn()).toBeEnabled())
    type(keyField(), '   ')
    expect(testBtn()).toBeDisabled()
    fireEvent.click(testBtn())
    expect(calls(fetchFn, 'PUT', CONFIG)).toHaveLength(0)
  })

  it('an empty key with no stored key disables Test', async () => {
    renderStep({})
    await waitFor(() => expect(screen.getByTestId('setup-llm-endpoint'))
      .toHaveValue('https://llm.example/v1'))
    expect(testBtn()).toBeDisabled()
  })

  it('a stored key is never sent back: the PUT leaves llm.api_key out', async () => {
    const { fetchFn } = renderStep({
      [`GET ${CONFIG}`]: { json: config({ key: 'sk-***' }) },
      [`PUT ${CONFIG}`]: { json: receipt },
      [TEST]: { json: { class: 'ok', latency_ms: 5 } },
    })
    await waitFor(() => expect(testBtn()).toBeEnabled())
    fireEvent.click(testBtn())
    await waitFor(() => expect(result()).toHaveTextContent('answered'))
    const body = JSON.parse(calls(fetchFn, 'PUT', CONFIG)[0][1].body)
    expect(body).not.toHaveProperty('llm.api_key')
  })

  it.each([
    ['auth', /refused the key/],
    ['rate', /rate limiting/],
    ['timeout', /did not answer in time/],
  ])('a %s probe shows its own message beside the field and does not finish',
    async (cls, want) => {
      const { onDone } = renderStep({
        [`PUT ${CONFIG}`]: { json: receipt },
        [TEST]: { json: { class: cls, error: 'provider said no' } },
      })
      await waitFor(() => expect(screen.getByTestId('setup-llm-endpoint'))
        .toHaveValue('https://llm.example/v1'))
      type(keyField(), 'sk-bad')
      fireEvent.click(testBtn())
      await waitFor(() => expect(result()).toHaveTextContent(want))
      expect(result()).toHaveAttribute('role', 'alert')
      expect(onDone).not.toHaveBeenCalled()
    })

  it('a stale write (409) says another admin saved first and tests nothing', async () => {
    const { fetchFn, onDone } = renderStep({
      [`PUT ${CONFIG}`]: { status: 409, json: { error: 'configuration changed' } },
    })
    await waitFor(() => expect(screen.getByTestId('setup-llm-endpoint'))
      .toHaveValue('https://llm.example/v1'))
    type(keyField(), 'sk-x')
    fireEvent.click(testBtn())
    await waitFor(() => expect(result()).toHaveTextContent(/Another admin/))
    expect(calls(fetchFn, 'POST', '/api/v1/llm/test')).toHaveLength(0)
    expect(onDone).not.toHaveBeenCalled()
  })

  it('a YAML-managed configuration shows the YAML to paste and saves nothing', async () => {
    const { fetchFn } = renderStep({
      [`GET ${CONFIG}`]: { json: config({ readOnly: true }) },
      [TEST]: { json: { class: 'ok', latency_ms: 9 } },
    })
    await waitFor(() => expect(screen.getByTestId('setup-yaml')).toBeInTheDocument())
    expect(screen.queryByTestId('setup-llm-key')).toBeNull()
    expect(testBtn()).toHaveTextContent(/test active model/i)
    expect(screen.getByTestId('setup-yaml')).toHaveTextContent('endpoint: https://llm.example/v1')
    expect(screen.getByTestId('setup-yaml')).toHaveTextContent('${LLM_API_KEY}')
    fireEvent.click(testBtn())
    await waitFor(() => expect(result()).toHaveTextContent('answered'))
    expect(calls(fetchFn, 'PUT', CONFIG)).toHaveLength(0)
    expect(calls(fetchFn, 'POST', '/api/v1/llm/test')[0][1].body).toBeUndefined()
  })

  it('Skip says what skipping costs through the wizard', () => {
    const { onSkip } = renderStep({})
    fireEvent.click(screen.getByRole('button', { name: /skip/i }))
    expect(onSkip).toHaveBeenCalledWith('model')
  })
})

describe('model configuration boundary', () => {
  const get = 'GET ' + CONFIG
  const put = 'PUT ' + CONFIG
  const noWrites = fetchFn => {
    expect(calls(fetchFn, 'PUT', CONFIG)).toHaveLength(0)
    expect(calls(fetchFn, 'POST', '/api/v1/llm/test')).toHaveLength(0)
  }

  it('shows a neutral loading state and refuses to guess model configuration', async () => {
    let finish
    const { fetchFn } = renderStep({ [get]: () => new Promise(resolve => { finish = resolve }) })
    expect(screen.getByRole('status')).toHaveTextContent(/reading model settings/i)
    expect(screen.queryByText(/on by default/i)).toBeNull()
    expect(testBtn()).toBeDisabled()
    await act(async () => finish({ json: config({ enabled: false }) }))
    expect(screen.getByTestId('setup-llm-intro')).toHaveTextContent(/off in this configuration/i)
    expect(testBtn()).toHaveTextContent(/enable.*test/i)
    noWrites(fetchFn)
  })

  it.each([undefined, null, 0, -1, '7', 1.5, 2 ** 53])(
    'blocks writes for unverified generation %#', async desired_generation => {
      const { fetchFn } = renderStep({ [get]: {
        json: { ...config({ key: '***' }), desired_generation },
      } })
      expect(await screen.findByRole('alert')).toHaveTextContent(/model settings/i)
      expect(testBtn()).toBeDisabled()
      fireEvent.click(testBtn())
      noWrites(fetchFn)
    })

  it.each([
    { status: 503 }, { text: 'bad' }, { json: null }, { json: {} },
    { json: { ...config(), read_only: 'true' } },
    { json: { ...config(), config: {} } }, { json: config({ enabled: 'sometimes' }) },
    () => Promise.reject(new Error('network interrupted')),
  ])('fails closed until a retry reads the current settings %#', async failure => {
    const { fetchFn } = renderStep({ [get]: [failure, { json: config({ key: '***' }) }] })
    expect(await screen.findByTestId('setup-llm-config-error')).toHaveTextContent(/model settings/i)
    expect(screen.queryByText(/on by default/i)).toBeNull()
    expect(testBtn()).toBeDisabled()
    fireEvent.click(screen.getByRole('button', { name: /retry.*settings/i }))
    await waitFor(() => expect(testBtn()).toBeEnabled())
    expect(calls(fetchFn, 'GET', CONFIG)).toHaveLength(2)
    noWrites(fetchFn)
  })

  it('keeps a disabled file-managed model off until a new read confirms activation', async () => {
    const off = config({ enabled: false, readOnly: true, key: '***' })
    const active = config({ enabled: true, readOnly: true, key: '***' })
    const { fetchFn } = renderStep({ [get]: [{ json: off }, { json: active }] })
    const intro = await screen.findByTestId('setup-llm-intro')
    expect(intro).toHaveTextContent(/off in this configuration/i)
    expect(intro).toHaveTextContent(/YAML/i)
    expect(intro).not.toHaveTextContent(/saves it|turns them on/i)
    expect(testBtn()).toBeDisabled()
    expect(screen.queryByTestId('setup-llm-key')).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: /reload.*settings/i }))
    await waitFor(() => expect(testBtn()).toBeEnabled())
    noWrites(fetchFn)
  })

  it('uses fresh credentials and generation after a conflicting admin edit', async () => {
    const changed = config()
    changed.desired_generation = changed.active_generation = 15
    changed.config['llm.model'].value = 'model-c'
    const { fetchFn } = renderStep({ [get]: [{ json: config() }, { json: changed }],
      [put]: [{ status: 409 }, { json: { ...receipt, desired_generation: 16,
        active_generation: 16 } }], [TEST]: { json: { class: 'ok', latency_ms: 1 } } })
    await screen.findByTestId('setup-llm-intro')
    type(keyField(), 'first-draft')
    type(screen.getByTestId('setup-llm-model'), 'old')
    fireEvent.click(testBtn())
    await waitFor(() => expect(result()).toHaveTextContent(/another admin/i))
    await waitFor(() => expect(screen.getByTestId('setup-llm-model')).toHaveValue('model-c'))
    expect(keyField()).toHaveValue('')
    expect(testBtn()).toBeDisabled()
    type(keyField(), 'second-draft')
    fireEvent.click(testBtn())
    await waitFor(() => expect(result()).toHaveTextContent(/answered/i))
    const writes = calls(fetchFn, 'PUT', CONFIG).map(([, init]) => JSON.parse(init.body))
    expect(writes.map(w => w.expected_generation)).toEqual([7, 15])
    expect(writes[1]).toMatchObject({ 'llm.model': 'model-c', 'llm.api_key': 'second-draft' })
    expect(calls(fetchFn, 'POST', '/api/v1/llm/test')).toHaveLength(1)
  })

  it.each([
    null, {}, { ...receipt, status: 'failed' }, { ...receipt, desired_generation: 6 },
    { ...receipt, active_generation: 7 }, { ...receipt, active_generation: null },
    { ...receipt, pending_restart: ['llm.enabled'] }, { ...receipt, pending_restart: 'llm.model' },
    { ...receipt, component_status: { llm: 'commit_failed' } },
  ])('never tests an unconfirmed or pending model configuration %#', async resultBody => {
    const { fetchFn, onDone } = renderStep({ [put]: { json: resultBody } })
    await screen.findByTestId('setup-llm-intro')
    type(keyField(), 'synthetic-draft')
    fireEvent.click(testBtn())
    await waitFor(() => expect(result()).toHaveTextContent(/active model|restart|confirm/i))
    expect(calls(fetchFn, 'POST', '/api/v1/llm/test')).toHaveLength(0)
    expect(onDone).not.toHaveBeenCalled()
  })

  it.each([
    [() => Promise.reject(new Error('an opaque failure')), /confirm/i],
    [{ status: 400, json: { error: 'synthetic-private-value' } }, /HTTP 400/i],
  ])('never probes after an uncertain or rejected save %#', async (failure, message) => {
    const { fetchFn, onDone } = renderStep({ [put]: failure })
    await screen.findByTestId('setup-llm-intro')
    type(keyField(), 'synthetic-private-value')
    fireEvent.click(testBtn())
    await waitFor(() => expect(result()).toHaveTextContent(message))
    await waitFor(() => expect(calls(fetchFn, 'GET', CONFIG)).toHaveLength(2))
    expect(document.body).not.toHaveTextContent('synthetic-private-value')
    expect(calls(fetchFn, 'POST', '/api/v1/llm/test')).toHaveLength(0)
    expect(onDone).not.toHaveBeenCalled()
  })

  it('does not retry a charged probe after losing the response', async () => {
    const { fetchFn, onDone } = renderStep({ [put]: { json: receipt },
      [TEST]: () => Promise.reject(new Error('link interrupted')) })
    await screen.findByTestId('setup-llm-intro')
    type(keyField(), 'temporary-value')
    fireEvent.click(testBtn())
    await waitFor(() => expect(result()).toHaveTextContent(/test unavailable/i))
    expect(calls(fetchFn, 'POST', '/api/v1/llm/test')).toHaveLength(1)
    expect(calls(fetchFn, 'PUT', CONFIG)).toHaveLength(1)
    expect(onDone).not.toHaveBeenCalled()
  })

  it('leaving during a save never starts a late charged probe', async () => {
    let finish
    const { fetchFn, onDone, unmount } = renderStep({
      [put]: () => new Promise(resolve => { finish = resolve }),
    })
    await screen.findByTestId('setup-llm-intro')
    type(keyField(), 'temporary-value')
    fireEvent.click(testBtn())
    expect(calls(fetchFn, 'PUT', CONFIG)).toHaveLength(1)
    unmount()
    await act(async () => finish({ json: receipt }))
    expect(calls(fetchFn, 'POST', '/api/v1/llm/test')).toHaveLength(0)
    expect(onDone).not.toHaveBeenCalled()
  })

  it('blocks testing a model which is still waiting for a restart', async () => {
    const { fetchFn } = renderStep({ [get]: {
      json: { ...config({ key: '***' }), active_generation: 6, pending_restart: ['llm.model'] },
    } })
    expect(await screen.findByRole('alert')).toHaveTextContent(/restart/i)
    expect(testBtn()).toBeDisabled()
    expect(screen.getByRole('button', { name: /reload model settings/i })).toBeVisible()
    noWrites(fetchFn)
  })

  it('tests the new configuration once and keeps its generation after a refused key', async () => {
    let release
    const { fetchFn } = renderStep({
      [put]: [() => new Promise(resolve => { release = resolve }),
        { json: { ...receipt, active_generation: 9, desired_generation: 9 } }],
      [TEST]: [{ json: { class: 'auth' } }, { json: { class: 'ok', latency_ms: 5 } }],
    })
    await screen.findByTestId('setup-llm-intro')
    type(keyField(), 'before')
    fireEvent.click(testBtn())
    expect(testBtn()).toBeDisabled()
    fireEvent.click(testBtn())
    await act(async () => release({ json: receipt }))
    expect(result()).toHaveTextContent(/refused/i)
    expect(keyField()).toHaveValue('')
    type(keyField(), 'replacement')
    fireEvent.click(testBtn())
    await waitFor(() => expect(result()).toHaveTextContent(/answered/i))
    expect(calls(fetchFn, 'PUT', CONFIG).map(([, init]) =>
      JSON.parse(init.body).expected_generation)).toEqual([7, 8])
    expect(calls(fetchFn, 'POST', '/api/v1/llm/test')).toHaveLength(2)
  })
})
