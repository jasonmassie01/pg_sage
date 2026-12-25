import { useEffect, useRef, useState } from 'react'
import { llmTestMessage } from './wizardState'
import {
  Notice, PrimaryButton, SkipButton, TextField, YamlBlock, postJSON, putJSON, requestJSON,
} from './parts'

const CONFIG_URL = '/api/v1/config/global'
const unavailable = 'Could not verify the model settings. Retry before making a change.'
const unconfirmed = 'Could not confirm the new model settings. Check them before testing.'
const restart = 'The saved model settings need a restart. Restart pg_sage, then reload settings.'
const generation = value => Number.isSafeInteger(value) && value > 0

function activation(body) {
  const { active_generation: active, desired_generation: desired, pending_restart: pending } = body
  if (!generation(active) || !generation(desired) || active > desired) return 'unknown'
  if (pending != null &&
      (!Array.isArray(pending) || pending.some(p => typeof p !== 'string'))) return 'unknown'
  if (pending?.some(p => p.startsWith('llm.')) || body.component_status?.llm === 'commit_failed') {
    return 'restart'
  }
  return active === desired ? 'active' : 'unknown'
}

async function readModelConfig() {
  const res = await requestJSON(CONFIG_URL).catch(error => {
    if (!(error instanceof Error)) throw error
    return null
  })
  const body = res?.body
  if (!res?.ok || !body?.config) return { error: unavailable }
  const v = key => body.config['llm.' + key]?.value
  const state = activation(body)
  if (state === 'unknown' || ![undefined, false, true].includes(body.read_only) ||
      ![false, true, 'false', 'true'].includes(v('enabled')) ||
      ['endpoint', 'model', 'api_key'].some(key => typeof v(key) !== 'string')) {
    return { error: unavailable }
  }
  return { readOnly: body.read_only === true, pending: state === 'restart',
    generation: body.desired_generation, endpoint: v('endpoint'), model: v('model'),
    storedKey: Boolean(v('api_key').trim()), disabled: String(v('enabled')) === 'false' }
}

function useModelConfig() {
  const [cfg, setConfig] = useState(null)
  const [attempt, retry] = useState(0)
  useEffect(() => {
    let current = true
    readModelConfig().then(next => { if (current) setConfig(next) })
    return () => { current = false }
  }, [attempt])
  function reload() {
    setConfig(null)
    retry(n => n + 1)
  }
  return { cfg, setConfig, reload }
}

function modelYAML(endpoint, model) {
  return ['llm:', '  enabled: true', `  endpoint: ${endpoint}`, `  model: ${model}`,
    '  api_key: ${LLM_API_KEY}  # set from your secret store'].join('\n')
}

// The probe tests the active service. A successful HTTP save can still leave
// model fields waiting for a restart. Never credit a probe of an older model.
async function saveModel(cfg, fields) {
  const values = { 'llm.enabled': true, 'llm.endpoint': fields.endpoint,
    'llm.model': fields.model, expected_generation: cfg.generation }
  if (fields.key !== '') values['llm.api_key'] = fields.key
  const { status, ok, body } = await putJSON(CONFIG_URL, values)
  if (status === 409) {
    return { error: 'Another admin changed the settings. Review the latest values and try again.' }
  }
  if (!ok) return { error: `Could not save model settings (HTTP ${status}). Check the values.` }
  if (body?.status !== 'updated' ||
      ![cfg.generation, cfg.generation + 1].includes(body.desired_generation)) {
    return { error: unconfirmed }
  }
  const state = activation(body)
  if (state === 'unknown') return { error: unconfirmed }
  return { ...cfg, generation: body.desired_generation, disabled: false,
    endpoint: fields.endpoint, model: fields.model, storedKey: true, pending: state === 'restart' }
}

function canTest(cfg, fields) {
  if (!cfg || cfg.error || cfg.pending || !generation(cfg.generation)) return false
  if (!fields.endpoint.trim() || !fields.model.trim()) return false
  if (cfg.readOnly) return !cfg.disabled
  return fields.key === '' ? cfg.storedKey : Boolean(fields.key.trim())
}

function useModelTest({ cfg, setConfig, reload }, reset, onDone) {
  const [busy, setBusy] = useState(false)
  const [result, setResult] = useState(null)
  const mounted = useRef(false)
  useEffect(() => {
    mounted.current = true
    return () => { mounted.current = false }
  }, [])
  async function run(fields) {
    if (busy || !canTest(cfg, fields)) return
    setBusy(true)
    setResult(null)
    let saving = !cfg.readOnly
    try {
      if (saving) {
        const saved = await saveModel(cfg, fields)
        if (!mounted.current) return
        reset()
        if (saved.error) {
          setResult({ ok: false, text: saved.error })
          reload()
          return
        }
        setConfig(saved)
        if (saved.pending) return
        saving = false
      }
      const res = await postJSON('/api/v1/llm/test')
      if (!mounted.current) return
      const msg = llmTestMessage(res.body, res.status)
      setResult(msg)
      if (msg.ok) onDone('model')
    } catch (error) {
      if (!mounted.current) return
      if (!(error instanceof Error)) throw error
      if (saving) {
        reset()
        reload()
      }
      setResult({ ok: false, text: saving ? unconfirmed : 'Model test unavailable. Try again.' })
    } finally {
      if (mounted.current) setBusy(false)
    }
  }
  return { busy, result, run, clear: () => setResult(null) }
}

function Fields({ cfg, fields, set }) {
  if (cfg.readOnly) return <YamlBlock yaml={modelYAML(cfg.endpoint, cfg.model)}
    intro="Update your YAML file and reload pg_sage to apply a change." />
  return (
    <div className="grid gap-3 sm:grid-cols-3">
      <TextField label="Provider endpoint" testId="setup-llm-endpoint" value={fields.endpoint}
        onChange={v => set('endpoint', v)} placeholder="https://api.openai.com/v1" />
      <TextField label="Model" testId="setup-llm-model" value={fields.model}
        onChange={v => set('model', v)} />
      <TextField label="API key" testId="setup-llm-key" type="password" value={fields.key}
        onChange={v => set('key', v)} placeholder={cfg.storedKey ? '(stored)' : ''} />
    </div>
  )
}

function ModelInfo({ cfg, retry }) {
  if (!cfg) return <p role="status">Reading model settings…</p>
  const status = cfg.disabled
    ? 'LLM features (explanations, briefings, Ask) are off in this configuration.'
    : 'LLM features (explanations, briefings, Ask) are on by default and need a model.'
  const help = cfg.readOnly
    ? 'YAML controls these settings. You can only test the active model here.'
    : 'Testing saves the settings and sends one request against the model budget.'
  return <>
    {cfg.error || cfg.pending
      ? <Notice testId={cfg.error ? 'setup-llm-config-error' : 'setup-llm-result'}>
        {cfg.error || restart}</Notice>
      : <p data-testid="setup-llm-intro" className="text-sm"
        style={{ color: 'var(--text-secondary)' }}>{status} {help}</p>}
    {(cfg.error || cfg.pending || cfg.readOnly) && (
      <button type="button" className="text-sm underline min-h-11" onClick={retry}>
        {cfg.error ? 'Retry model settings' : 'Reload model settings'}
      </button>
    )}
  </>
}

function testLabel(cfg) {
  if (cfg?.readOnly) return 'Test active model'
  return cfg?.disabled ? 'Enable and test' : 'Save and test'
}

export function ModelStep({ onDone, onSkip }) {
  const state = useModelConfig()
  const { cfg, reload } = state
  const [edits, setEdits] = useState({})
  const reset = () => setEdits({})
  const test = useModelTest(state, reset, onDone)
  const fields = { endpoint: edits.endpoint ?? cfg?.endpoint ?? '',
    model: edits.model ?? cfg?.model ?? '', key: edits.key ?? '' }
  function set(key, value) {
    test.clear()
    setEdits(previous => ({ ...previous, [key]: value }))
  }
  return (
    <fieldset disabled={test.busy} className="min-w-0 space-y-3">
      <ModelInfo cfg={cfg} retry={() => { reset(); test.clear(); reload() }} />
      {cfg && !cfg.error && !cfg.pending && <Fields cfg={cfg} fields={fields} set={set} />}
      <div className="flex flex-wrap items-center gap-3">
        <PrimaryButton testId="setup-llm-test" disabled={!canTest(cfg, fields) || test.busy}
          onClick={() => test.run(fields)}>{test.busy ? 'Testing…' : testLabel(cfg)}</PrimaryButton>
        {test.result && (
          <Notice testId="setup-llm-result" ok={test.result.ok}>{test.result.text}</Notice>
        )}
      </div>
      <SkipButton step="model" onSkip={onSkip} />
    </fieldset>
  )
}
