import { test, expect, Page } from '@playwright/test';
import { login, getConsoleErrors } from './helpers';
import { seedAction, fixtureSQL } from './action-fixtures';

const ADMIN_EMAIL = process.env.PG_SAGE_ADMIN_EMAIL || 'admin@pg-sage.local';
const ADMIN_PASS = process.env.PG_SAGE_ADMIN_PASS || 'admin';

type PendingAction = {
  id: number | string;
  database_name: string;
  finding_id: number | string;
  proposed_sql: string;
  status: string;
};

type Finding = {
  id: number | string;
  category: string;
  title?: string;
  object_identifier?: string;
  detail?: unknown;
  action_log_id?: number | string | null;
};

type ActionLogEntry = {
  id: number | string;
  finding_id?: number | string | null;
  outcome?: string;
  verification_verdict?: string;
  sql_executed?: string;
};

async function fetchPending(page: Page): Promise<PendingAction[]> {
  return page.evaluate(async () => {
    const res = await fetch('/api/v1/actions/pending', {
      credentials: 'include',
    });
    if (!res.ok) {
      throw new Error(`pending actions failed: ${res.status}`);
    }
    const json = await res.json();
    return json.pending;
  });
}

async function rowForAction(page: Page, action: PendingAction) {
  // Approval cards are the default; the workflow below exercises the
  // existing table controls and identifies the exact queued action.
  await page.getByRole('button', { name: 'Table view', exact: true }).click();
  const row = page.locator('tbody tr')
    .filter({
      has: page.locator(`td:text-is("${action.database_name}")`),
    })
    .filter({
      has: page.locator(`td:text-is("${action.finding_id}")`),
    });
  await expect(row).toHaveCount(1);
  return row;
}

async function fetchFindings(
  page: Page,
  database: string,
  status: 'open' | 'resolved',
): Promise<Finding[]> {
  return page.evaluate(async ({ database, status }) => {
    const res = await fetch(
      `/api/v1/findings?status=${status}&database=${
        encodeURIComponent(database)
      }&limit=200`,
      { credentials: 'include' },
    );
    if (!res.ok) {
      throw new Error(`findings ${status} failed: ${res.status}`);
    }
    const json = await res.json();
    return json.findings || [];
  }, { database, status });
}

type DatabaseConfig = {
  desired_generation: number;
  config: Record<string, { value: unknown; source: string }>;
};

async function databaseConfig(page: Page, id: number): Promise<DatabaseConfig> {
  const res = await page.request.get(`/api/v1/config/databases/${id}`);
  expect(res.status(), await res.text()).toBe(200);
  return res.json();
}

// setTrustLevel sets one database's trust level and returns the level it
// replaced. A database's trust level is a durable policy: it is set back,
// never deleted to inherit the global one.
async function setTrustLevel(page: Page, name: string, level: string): Promise<{
  id: number; previous: string;
}> {
  const managed = await page.request.get('/api/v1/databases/managed');
  expect(managed.status()).toBe(200);
  const db = ((await managed.json()).databases || [])
    .find((d: { name: string }) => d.name === name);
  expect(db, `managed database ${name}`).toBeTruthy();
  const before = await databaseConfig(page, db.id);
  const res = await page.request.put(`/api/v1/config/databases/${db.id}`, {
    data: { 'trust.level': level, expected_generation: before.desired_generation },
  });
  expect(res.status(), await res.text()).toBe(200);
  const after = await databaseConfig(page, db.id);
  expect(after.config['trust.level'].value).toBe(level);
  return { id: db.id, previous: String(before.config['trust.level'].value) };
}

test.describe.serial('Actions workflow', () => {
  let consoleErrors: string[];

  test.beforeEach(async ({ page }) => {
    consoleErrors = getConsoleErrors(page);
    await login(page, ADMIN_EMAIL, ADMIN_PASS);
  });

  test.afterEach(async () => {
    expect(consoleErrors).toEqual([]);
  });

  test('rejects a pending action from the UI and removes it from pending', async ({
    page,
  }) => {
    const queueID = seedAction('reject');
    const pending = await fetchPending(page);
    const target = pending.find((a) =>
      Number(a.id) === queueID && a.database_name === 'health_test' &&
      a.proposed_sql.startsWith('DROP INDEX CONCURRENTLY'),
    );
    expect(target, 'seeded rejection action must be returned').toBeTruthy();

    await page.goto('/#/actions');
    await page.getByTestId('actions-tab-pending').click();

    const row = await rowForAction(page, target!);
    await row.getByTestId('reject-button').click();

    const reason = page.getByPlaceholder('Reason for rejection');
    await expect(reason).toBeVisible();
    await reason.fill('e2e reject workflow');

    const rejectResponse = page.waitForResponse((res) =>
      res.url().includes(`/api/v1/actions/${target!.id}/reject`) &&
      res.status() === 200,
    );
    await page.getByRole('button', { name: 'Confirm Reject' }).click();
    const rejectJson = await (await rejectResponse).json();
    expect(rejectJson.ok).toBe(true);
    expect(rejectJson.database).toBe('health_test');

    await expect(page.locator('main').getByText(
      `Action ${target!.id} rejected`,
    )).toBeVisible();

    expect(fixtureSQL('health_test', `SELECT to_regclass(
      'public.e2e_workflow_reject_idx') IS NOT NULL`)).toBe('t');
    const after = await fetchPending(page);
    expect(after.some((a) => a.id === target!.id &&
      a.database_name === target!.database_name)).toBe(false);
  });

  test('approves a pending create-index action and keeps it resolved after refresh', async ({
    page,
  }) => {
    // Approve and run needs a database that may change: Ask first
    // (advisory trust, approval mode). The fixture's targets only watch, so
    // testdb is raised for this test and set back after it.
    const trust = await setTrustLevel(page, 'testdb', 'advisory');
    try {
      const queueID = seedAction('approve');
      const pending = await fetchPending(page);
      const target = pending.find((a) =>
        Number(a.id) === queueID && a.database_name === 'testdb' &&
        a.proposed_sql.includes(
          'CREATE INDEX CONCURRENTLY e2e_workflow_idx ON public.e2e_workflow_orders',
        ),
      );
      expect(target, 'seeded approval action must be returned').toBeTruthy();

      // Reload: the shell read each database's trust level at sign-in.
      await page.goto('/#/actions');
      await page.reload();
      await page.getByTestId('actions-tab-pending').click();

      const row = await rowForAction(page, target!);
      const approveResponse = page.waitForResponse((res) =>
        res.url().includes(`/api/v1/actions/${target!.id}/approve`) &&
        res.status() === 200,
      );
      await row.getByTestId('approve-button').click();
      const approveJson = await (await approveResponse).json();

      expect(approveJson.ok, JSON.stringify(approveJson)).toBe(true);
      expect(approveJson.executed).toBe(true);
      expect(approveJson.database).toBe(target!.database_name);
      expect(approveJson.action_log_id).toBeGreaterThan(0);
      expect(fixtureSQL('testdb', `SELECT indisvalid AND indisready FROM pg_index
        WHERE indexrelid = 'public.e2e_workflow_idx'::regclass`)).toBe('t');

      // approvalOutcome.js: an executed approval names its verification.
      await expect(page.locator('main').getByText(
        /^Approved and executed; verification: /,
      )).toBeVisible();

      const after = await fetchPending(page);
      expect(after.some((a) => a.id === target!.id &&
        a.database_name === target!.database_name)).toBe(false);

      const actionLog = await page.evaluate(async ({ database, actionLogID }) => {
        const res = await fetch(
          `/api/v1/actions?database=${encodeURIComponent(database)}&limit=100`,
          { credentials: 'include' },
        );
        if (!res.ok) {
          throw new Error(`actions log failed: ${res.status}`);
        }
        const json = await res.json();
        return (json.actions || []).find((a) =>
          Number(a.id) === Number(actionLogID)
        ) || null;
      }, {
        database: target!.database_name,
        actionLogID: approveJson.action_log_id,
      }) as ActionLogEntry | null;

      expect(actionLog, 'approved action should be visible in executed log')
        .toBeTruthy();
      expect(Number(actionLog!.finding_id)).toBe(Number(target!.finding_id));
      // The fixture has no predicted gain or measured workload. Executing
      // its DDL must not manufacture verified performance credit.
      expect(actionLog!.outcome).toBe('unverifiable');
      expect(actionLog!.verification_verdict).toBe('unverifiable');
      expect(actionLog!.sql_executed).toContain(
        'CREATE INDEX CONCURRENTLY e2e_workflow_idx ON public.e2e_workflow_orders',
      );

      const findingState = await page.evaluate(async (target) => {
        const [openRes, resolvedRes] = await Promise.all([
          fetch(
            `/api/v1/findings?status=open&database=${
              encodeURIComponent(target.database_name)
            }&limit=100`,
            { credentials: 'include' },
          ),
          fetch(
            `/api/v1/findings?status=resolved&database=${
              encodeURIComponent(target.database_name)
            }&limit=100`,
            { credentials: 'include' },
          ),
        ]);
        const [openJson, resolvedJson] = await Promise.all([
          openRes.json(),
          resolvedRes.json(),
        ]);
        return {
          open: (openJson.findings || [])
            .find((f) => Number(f.id) === Number(target.finding_id)) || null,
          resolved: (resolvedJson.findings || [])
            .find((f) => Number(f.id) === Number(target.finding_id)) || null,
        };
      }, target);

      expect(findingState.open).toBeNull();
      expect(findingState.resolved).toBeTruthy();
      expect(Number(findingState.resolved.action_log_id))
        .toBe(approveJson.action_log_id);

      await page.waitForTimeout(12_000);

      const refreshedOpen = await fetchFindings(
        page,
        target!.database_name,
        'open',
      );
      expect(
        refreshedOpen.some((f) => Number(f.id) === Number(target!.finding_id)),
        'approved action finding must not reopen after refresh',
      ).toBe(false);

      const refreshedResolved = await fetchFindings(
        page,
        target!.database_name,
        'resolved',
      );
      const resolvedFinding = refreshedResolved.find((f) =>
        Number(f.id) === Number(target!.finding_id)
      );
      expect(resolvedFinding).toBeTruthy();
      expect(Number(resolvedFinding!.action_log_id))
        .toBe(approveJson.action_log_id);
    } finally {
      await setTrustLevel(page, 'testdb', trust.previous);
    }
  });
});
