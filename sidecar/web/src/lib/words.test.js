import { describe, expect, it } from 'vitest'
import examples from '../../../internal/words/testdata/format.json'
import { clock, count, countOf, day, duration, percent, size, slower } from './words'

const functions = {
  clock: ({ value, now, zone }) => clock(value, now, zone),
  day: ({ value, zone }) => day(value, zone),
  countOf: ({ value }) => countOf(Number(value), 'session', 'sessions'),
  count: ({ value }) => count(Number(value)),
  percent: ({ value }) => percent(Number(value)),
  size: ({ value }) => size(Number(value)),
  duration: ({ value }) => duration(Number(value)),
  slower: ({ value }) => slower(Number(value)),
}

describe('operator wording in the UI and service', () => {
  it('shares enough examples to pin every operation', () => {
    expect(examples.length).toBeGreaterThanOrEqual(60)
    expect(new Set(examples.map(ex => ex.op))).toEqual(new Set(Object.keys(functions)))
  })
  it.each(examples)('$op $value $zone', ex => {
    expect(functions[ex.op](ex)).toBe(ex.want)
  })
  it.each([null, undefined, -1, NaN, Infinity, '7'])('rejects an unknown measure %s', value => {
    for (const format of [count, duration, slower, size, percent]) expect(format(value)).toBe('')
    expect(countOf(value, 'session', 'sessions')).toBe('')
  })
  it('uses the selected day over midnight and the prior year', () => {
    const zone = 'America/Chicago'
    expect(clock('2026-12-22T04:25Z', '2026-12-22T09:00Z', zone)).toBe('21 Dec 22:25')
    expect(clock('2026-12-22T04:25Z', '2027-01-01T09:00Z', zone)).toBe('21 Dec 2026 22:25')
    expect(day('bad-date', zone)).toBe('')
    expect(clock(null, 0, zone)).toBe('')
  })
})
