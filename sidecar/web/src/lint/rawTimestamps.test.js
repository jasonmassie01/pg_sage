import { expect, it } from 'vitest'

const files = import.meta.glob([
  '../pages/AutonomyPage.jsx', '../pages/autonomy/*.jsx', '../pages/settings/*.jsx',
  '../pages/cases/*.jsx', '../pages/notifications/*.jsx', '../pages/runbooks/*.jsx',
  '!../**/*.test.jsx',
], { query: '?raw', import: 'default', eager: true })

// Exclude machine-readable dateTime, key and timestamp props. Visible text
// and titles must follow the viewer's time zone, even in advanced panels.
const raw = /(?:^|[^=]|title=)\{\w+\.\w+_at\}/

it('detects raw text and title fields, while allowing helper and component inputs', () => {
  expect(raw.test('<span>{x.signed_at}</span>')).toBe(true)
  expect(raw.test('<p title={row.started_at}>')).toBe(true)
  expect(raw.test('<TimeAgo timestamp={row.started_at} />')).toBe(false)
  expect(raw.test('{formatTime(row.started_at)}')).toBe(false)
})

it('never shows a raw timestamp on operator screens', () => {
  expect(Object.keys(files).length).toBeGreaterThan(20)
  for (const [name, source] of Object.entries(files)) {
    expect(source.split('\n').filter(line => raw.test(line)), name).toEqual([])
  }
})
