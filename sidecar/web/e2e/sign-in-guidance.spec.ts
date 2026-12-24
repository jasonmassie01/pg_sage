import { test, expect } from '@playwright/test'
import { mockAllAPIs, mockAuthMe } from './fixtures'

test.use({ timezoneId: 'UTC' })

// Go tests verify the header on the sidecar. Exercise that policy against
// the real production bundle, with all API traffic answered by fixtures.
const policy = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; " +
  "img-src 'self' data:; connect-src 'self'; object-src 'none'; base-uri 'none'; " +
  "form-action 'self'; frame-ancestors 'none'"

test('sign-in explains admission and recovery, then opens the dashboard', async ({ page }) => {
  const violations: string[] = []
  await page.exposeFunction('recordPolicy', (directive: string) => violations.push(directive))
  await page.addInitScript(() => {
    document.addEventListener('securitypolicyviolation', event => {
      const sink = window as Window & { recordPolicy: (name: string) => void }
      sink.recordPolicy(event.effectiveDirective)
    })
  })
  await page.route('**/', async route => {
    const response = await route.fetch()
    // The dev server uses inline HMR code. Production is a self-hosted bundle.
    if ((await response.text()).includes('/@vite/client')) return route.fulfill({ response })
    await route.fulfill({ response, headers: {
      ...response.headers(), 'content-security-policy': policy,
    } })
  })
  await mockAllAPIs(page)
  let ready = false
  await page.route('**/api/v1/auth/mode', r => r.fulfill({ json: { mode: 'session' } }))
  await page.route('**/api/v1/auth/me', r => ready
    ? r.fulfill({ json: mockAuthMe }) : r.fulfill({ status: 401, json: {} }))
  await page.route(url => url.pathname === '/api/v1/auth/login' && url.search === '?tz=UTC',
    r => ready
    ? r.fulfill({ json: mockAuthMe }) : r.fulfill({ status: 503, json: {
      code: 'own_store_away', error: 'Your password was not checked.',
      fix: 'Wait 5 seconds, then try again.', retry_after: 5,
    } }))
  const docResponse = await page.goto('/#/login?sso_error=not_on_list')
  if (process.env.CI) expect(docResponse?.headers()['content-security-policy']).toBe(policy)
  await expect(page.getByTestId('sso-error')).toContainText('Ask an administrator.')
  await page.getByTestId('login-email').fill('person@fixture.invalid')
  await page.getByTestId('login-password').fill('fixture')
  await page.getByTestId('login-submit').click()
  await expect(page.getByRole('alert')).toContainText('Wait 5 seconds, then try again.')
  ready = true
  await page.getByTestId('login-submit').click()
  await expect(page.getByTestId('user-email')).toBeVisible()
  await page.goto('/#/changes')
  await expect(page.getByRole('heading', { level: 1 })).toHaveText('Changes')
  expect(violations).toEqual([])
})
