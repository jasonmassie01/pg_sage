import { test, expect } from '@playwright/test';
import { login, getConsoleErrors } from './helpers';

const ADMIN_EMAIL = process.env.PG_SAGE_ADMIN_EMAIL || 'admin@pg-sage.local';
const ADMIN_PASS = process.env.PG_SAGE_ADMIN_PASS || 'admin';

async function fleetSummary(page) {
  return page.evaluate(async () => {
    const res = await fetch('/api/v1/databases', {
      credentials: 'include',
    });
    if (!res.ok) throw new Error(`databases failed: ${res.status}`);
    return res.json();
  });
}

function latestAnalyzerRun(data) {
  return Math.max(...(data.databases || []).map((db) =>
    Date.parse(db.status?.analyzer_last_run || '') || 0
  ));
}

test.describe.serial('Emergency stop', () => {
  test.setTimeout(120000);

  let consoleErrors: string[];

  test.beforeEach(async ({ page }) => {
    consoleErrors = getConsoleErrors(page);
    await login(page, ADMIN_EMAIL, ADMIN_PASS);
  });

  test.afterEach(async () => {
    expect(consoleErrors).toEqual([]);
  });

  test('stops actions, resumes, and monitoring continues afterward', async ({
    page,
  }) => {
    const before = await fleetSummary(page);
    const beforeAnalyzer = latestAnalyzerRun(before);
    expect(before.summary.total_databases).toBeGreaterThan(0);

    await page.goto('/#/settings');
    await page.getByTestId('header-emergency-stop').click();
    await expect(page.getByTestId('header-emergency-stop-dialog')).toBeVisible();

    const stopResponse = page.waitForResponse((res) =>
      res.url().includes('/api/v1/emergency-stop') &&
      res.status() === 200,
    );
    await page.getByTestId('header-emergency-stop-confirm').click();
    await stopResponse;

    await expect.poll(async () => {
      const data = await fleetSummary(page);
      return data.summary.emergency_stopped;
    }, { timeout: 10000 }).toBe(true);

    const resumeResponse = page.waitForResponse((res) =>
      res.url().includes('/api/v1/resume') &&
      res.status() === 200,
    );
    await page.getByTestId('header-emergency-resume').click();
    await page.getByTestId('header-emergency-resume-confirm').click();
    await resumeResponse;

    await expect.poll(async () => {
      const data = await fleetSummary(page);
      return data.summary.emergency_stopped;
    }, { timeout: 10000 }).toBe(false);

    await expect.poll(async () => {
      const data = await fleetSummary(page);
      return latestAnalyzerRun(data);
    }, {
      timeout: 90000,
      intervals: [5000, 10000, 15000, 20000],
    }).toBeGreaterThan(beforeAnalyzer);
  });

  // WEB-01: over plain HTTP a browser opens six connections to one host and
  // each visible tab holds one for its event stream. With eight tabs the
  // stop used to wait behind them and never reached pg_sage.
  test('a stop gets through with eight visible tabs open', async ({ page, context }) => {
    test.setTimeout(240000);
    const pages = [page];
    await page.goto('/#/changes');
    for (let i = 1; i < 8; i++) {
      const tab = await context.newPage();
      pages.push(tab);
      // The seventh waits until the server ends a stream, after 45 seconds.
      await tab.goto('/#/changes', { timeout: 60000 });
      await expect(tab.getByTestId('header-emergency-stop')).toBeVisible({ timeout: 60000 });
    }
    // Streams that the server has just ended come back after three seconds.
    await page.waitForTimeout(6000);

    await page.getByTestId('header-emergency-stop').click();
    await page.getByTestId('header-emergency-stop-confirm').click();
    await expect(page.getByText(/^All changes .*are stopped\./)).toBeVisible({ timeout: 2000 });
    expect((await fleetSummary(page)).summary.emergency_stopped).toBe(true);

    await page.getByTestId('header-emergency-resume').click();
    await page.getByTestId('header-emergency-resume-confirm').click();
    await expect(page.getByText(/^Resume recorded/)).toBeVisible();
    expect((await fleetSummary(page)).summary.emergency_stopped).toBe(false);
    for (const tab of pages.slice(1)) await tab.close();
  });

  test('a stop whose answer is lost is reported as what it is', async ({ page, context }) => {
    await page.goto('/#/changes');
    await context.route('**/api/v1/emergency-stop*', async (route) => {
      await route.fetch();
      await route.abort();
    });
    await page.getByTestId('header-emergency-stop').click();
    await page.getByTestId('header-emergency-stop-confirm').click();
    await expect(page.getByText(/^All changes .*are stopped\./)).toBeVisible();
    await context.unroute('**/api/v1/emergency-stop*');
    // The browser reports the lost request; it is the point of this test.
    const lost = consoleErrors.indexOf('Failed to load resource: net::ERR_FAILED');
    if (lost >= 0) consoleErrors.splice(lost, 1);
    await page.getByTestId('header-emergency-resume').click();
    await page.getByTestId('header-emergency-resume-confirm').click();
    await expect(page.getByText(/^Resume recorded/)).toBeVisible();
  });
});
