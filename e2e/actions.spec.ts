import { test, expect } from '@playwright/test';
import { login, getConsoleErrors } from './helpers';

const ADMIN_EMAIL = process.env.PG_SAGE_ADMIN_EMAIL || 'admin@pg-sage.local';
const ADMIN_PASS = process.env.PG_SAGE_ADMIN_PASS || 'admin';

test.describe('Actions', () => {
  let consoleErrors: string[];

  test.beforeEach(async ({ page }) => {
    consoleErrors = getConsoleErrors(page);
    await login(page, ADMIN_EMAIL, ADMIN_PASS);
    await page.goto('/#/actions');
  });

  test.afterEach(async () => {
    // getConsoleErrors already filters expected errors at collection time.
    expect(consoleErrors).toEqual([]);
  });

  // Verifies the actions page loads with tab buttons. The page is titled
  // Changes; its executed tab reads History and its pending tab Waiting on
  // you (ux-06a), with the test ids unchanged.
  test('actions page loads with tabs', async ({ page }) => {
    // Wait for the tab buttons to appear (proves API data loaded)
    const executedTab = page.getByTestId('actions-tab-executed');
    await expect(executedTab).toBeVisible();
    await expect(executedTab).toContainText('History');

    const pendingTab = page.getByTestId('actions-tab-pending');
    await expect(pendingTab).toBeVisible();
    await expect(pendingTab).toContainText('Waiting on you');
  });

  // Verifies switching between executed and pending tabs works
  test('can switch between executed and pending tabs', async ({ page }) => {
    // Wait for the tab buttons to appear (proves initial data loaded)
    const pendingTab = page.getByTestId('actions-tab-pending');
    await expect(pendingTab).toBeVisible();

    // Click the pending tab: it is selected and shows its cards or the
    // empty state.
    await pendingTab.click();
    await expect(pendingTab).toHaveAttribute('aria-selected', 'true');
    await expect(page.getByTestId('approval-cards')).toBeVisible();

    // Switch back to executed
    const executedTab = page.getByTestId('actions-tab-executed');
    await executedTab.click();
    await expect(executedTab).toHaveAttribute('aria-selected', 'true');
    await expect(pendingTab).toHaveAttribute('aria-selected', 'false');
  });

  // Verifies pending tab shows approve/reject buttons when pending actions exist
  test('pending tab shows approve/reject buttons (if pending actions exist)', async ({
    page,
  }) => {
    // Wait for the tab buttons to appear (proves initial data loaded)
    const pendingTab = page.getByTestId('actions-tab-pending');
    await expect(pendingTab).toBeVisible();

    // Click the pending tab
    await pendingTab.click();
    await expect(page.getByTestId('approval-cards')).toBeVisible();

    // Each approval card has Approve and Reject (ApprovalActions.jsx); with
    // nothing waiting, ApprovalCards.jsx renders approval-cards-empty.
    const approveButtons = page.getByTestId('approval-approve');
    const rejectButtons = page.getByTestId('approval-reject');
    const emptyState = page.getByTestId('approval-cards-empty');
    await expect(approveButtons.or(emptyState).first()).toBeVisible();

    const approveCount = await approveButtons.count();
    const emptyCount = await emptyState.count();

    // Exactly one of these holds: pending cards with both decisions, or
    // the empty state.
    expect(approveCount > 0 !== emptyCount > 0).toBe(true);
    expect(await rejectButtons.count()).toBe(approveCount);
  });
});
