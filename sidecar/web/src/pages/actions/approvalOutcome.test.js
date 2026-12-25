import { describe, expect, it } from 'vitest'
import { allowAlwaysOutcomeMessage, approvalOutcomeMessage } from './approvalOutcome'

// api-security-02: an approval whose outcome is unknown (the reply was lost)
// or that ran without its result being recorded answers 200 with ok:false.
// The toast must not say it did not run, nor that it executed and verified.
const reconcile = 'Reconcile the execution attempt before retrying.'

describe('approvalOutcomeMessage ambiguous outcomes', () => {
  it('says an indeterminate approval may have run', () => {
    const msg = approvalOutcomeMessage(200, { ok: false, status: 'indeterminate',
      error: reconcile })
    expect(msg.ok).toBe(false)
    expect(msg.text).not.toContain('did not run')
    expect(msg.text).toContain('may have run')
    expect(msg.text).toContain('execution attempt')
  })

  it('says an unrecorded approval ran but was not recorded', () => {
    const msg = approvalOutcomeMessage(200, { ok: false, status: 'executed_but_unrecorded',
      executed: true, error: reconcile })
    expect(msg.ok).toBe(false)
    expect(msg.text).not.toContain('verification')
    expect(msg.text).not.toContain('did not run')
    expect(msg.text).toContain('was not recorded')
    expect(msg.text).toContain('execution attempt')
  })

  it('reports the same for approve-and-allow, without claiming autonomy', () => {
    const msg = allowAlwaysOutcomeMessage(200, { ok: false, status: 'indeterminate',
      error: reconcile, allow_always: true })
    expect(msg.ok).toBe(false)
    expect(msg.text).toContain('may have run')
    expect(msg.text).not.toContain('runs unattended')
  })

  it('keeps a definite failure as did not run', () => {
    expect(approvalOutcomeMessage(200, { ok: false, status: 'failed', executed: false,
      error: 'lock timeout' }).text).toBe('The action did not run: lock timeout')
  })
})

describe('index drop evidence', () => {
  it.each([
    [409, 'content_changed', 'The other index is gone. This copy stays.'],
    [409, 'missing_privilege', 'The acting role needs CREATE on this schema.'],
    [200, 'changed_meanwhile', 'The other index disappeared. The index was built back.'],
  ])('shows the server reason for HTTP %s %s', (status, code, error) => {
    const body = { ok: false, status: 'failed', code, error, executed: false }
    for (const formatter of [approvalOutcomeMessage, allowAlwaysOutcomeMessage]) {
      expect(formatter(status, body)).toEqual({ ok: false, text: error })
    }
  })

  it('gives a reload instruction if a stale response has no readable reason', () => {
    for (const error of ['', null, '  ', {}]) {
      const msg = approvalOutcomeMessage(409, { code: 'content_changed', error })
      expect(msg.text).toContain('changed after this card was shown')
      expect(msg.ok).toBe(false)
    }
  })
})
