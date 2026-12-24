import { test, expect } from '@playwright/test';
import { login, getConsoleErrors } from './helpers';
import { fixtureTargets } from './fixture-targets';

const ADMIN_EMAIL = process.env.PG_SAGE_ADMIN_EMAIL || 'admin@pg-sage.local';
const ADMIN_PASS = process.env.PG_SAGE_ADMIN_PASS || 'admin';

test.describe('Navigation', () => {
  let consoleErrors: string[];

  test.beforeEach(async ({ page }) => {
    consoleErrors = getConsoleErrors(page);
    await login(page, ADMIN_EMAIL, ADMIN_PASS);
  });

  test.afterEach(async () => {
    // getConsoleErrors already filters expected errors (favicon 404,
    // 401 pre-login, fetch failures) at collection time.
    expect(consoleErrors).toEqual([]);
  });

  test('all nav links match their headings and keep the selected database', async ({ page }) => {
    const selected = fixtureTargets[1].name;
    const picker = page.getByTestId('database-picker');
    await picker.selectOption(selected);
    await page.getByTestId('sidebar-desktop').getByRole('button', { name: 'Advanced' }).click();
    const links = [
      { tid: 'nav-inbox', label: 'Inbox', path: '#/' },
      { tid: 'nav-cases', label: 'Issues', path: '#/issues' },
      { tid: 'nav-actions', label: 'Changes', path: '#/changes' },
      { tid: 'nav-databases', label: 'Fleet', path: '#/manage-databases' },
      { tid: 'nav-settings', label: 'Settings', path: '#/settings' },
    ];

    for (const { tid, label, path } of links) {
      const navLink = page.getByTestId(tid);
      await expect(navLink).toBeVisible();
      // Inbox may also show a live count.
      await expect(navLink).toContainText(label);
      await expect(navLink).toHaveAttribute('href', path);
      await navLink.click();
      await expect(page).toHaveURL(url => url.hash.split('?')[0] === path);
      await expect(navLink).toHaveAttribute('aria-current', 'page');
      await expect(page.locator('main header h1')).toHaveText(label);
      await expect(picker).toHaveValue(selected);
    }
  });

  // Verifies admin-only links are visible for admin users
  test('admin-only links visible for admin (fleet, settings)', async ({
    page,
  }) => {
    await page.getByTestId('sidebar-desktop').getByRole('button', { name: 'Advanced' }).click();
    const adminTids = [
      'nav-databases',
      'nav-settings',
    ];
    for (const tid of adminTids) {
      const navLink = page.locator(`[data-testid="${tid}"]`);
      await expect(navLink).toBeVisible();
    }
  });

  // Verifies no unexpected console errors during full page navigation
  test('no console errors on any page navigation', async ({ page }) => {
    const allHashes = [
      '#/', '#/cases', '#/actions', '#/settings',
      '#/manage-databases',
    ];

    for (const hash of allHashes) {
      await page.goto(`/${hash}`);
      // Wait for the main content area to be present
      await page.waitForSelector('main');
    }

    // Console errors are checked in afterEach
  });

  // Verifies the database picker header area renders without crashing
  test('database picker is present', async ({ page }) => {
    await page.goto('/');
    await page.waitForSelector('[data-testid="nav-inbox"]');

    const header = page.locator('main header');
    await expect(header).toBeVisible();
    const picker = header.getByRole('combobox', { name: 'Database scope' });
    await expect(picker).toBeVisible();
    const targets = fixtureTargets.map(target => target.name);
    await expect.poll(async () => picker.locator('option').evaluateAll(options =>
      options.map(option => option.getAttribute('value')).sort(),
    )).toEqual(['all', ...targets].sort());
  });
});
