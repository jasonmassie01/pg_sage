import { execFileSync } from 'child_process';
import { test, expect } from '@playwright/test';
import { login, getConsoleErrors } from './helpers';
import { object, rows } from './walkthrough-support';
import { fixtureTargets } from './fixture-targets';

const ADMIN_EMAIL = process.env.PG_SAGE_ADMIN_EMAIL || 'admin@pg-sage.local';
const ADMIN_PASS = process.env.PG_SAGE_ADMIN_PASS || 'admin';

function psql(sql: string) {
  execFileSync('docker', [
    'exec', fixtureTargets[0].container, 'psql',
    '-v', 'ON_ERROR_STOP=1',
    '-U', 'postgres',
    '-d', fixtureTargets[0].db,
    '-c', sql,
  ], { stdio: 'pipe' });
}

function seedHintLifecycleRows() {
  psql(`
    DELETE FROM sage.query_hints
     WHERE hint_text LIKE 'codex lifecycle %';

    INSERT INTO sage.query_hints
      (queryid, hint_text, symptom, status, before_cost, after_cost,
       created_at, verified_at, rolled_back_at)
    VALUES
      (910001, 'codex lifecycle active', 'seq_scan', 'active',
       100, 70, now(), NULL, NULL),
      (910002, 'codex lifecycle retired', 'seq_scan', 'retired',
       100, 60, now() - interval '1 minute', now(), NULL),
      (910003, 'codex lifecycle broken', 'seq_scan', 'broken',
       100, NULL, now() - interval '2 minutes', NULL, now());
  `);
}

test.describe('Query Hints lifecycle', () => {
  let consoleErrors: string[];

  test.beforeEach(async ({ page }) => {
    consoleErrors = getConsoleErrors(page);
    await login(page, ADMIN_EMAIL, ADMIN_PASS);
  });

  test.afterEach(async () => {
    expect(consoleErrors).toEqual([]);
  });

  test('API and UI show active, retired, and broken hints', async ({
    page,
  }) => {
    seedHintLifecycleRows();

    const allRes = await page.request.get('/api/v1/query-hints');
    expect(allRes.status()).toBe(200);
    const all = object(await allRes.json());
    const lifecycle = rows(all.hints).filter(h =>
      h.database_name === 'testdb' &&
      String(h.hint_text).startsWith('codex lifecycle '),
    );
    expect(new Set(lifecycle.map(h => h.status))).toEqual(
      new Set(['active', 'retired', 'broken']),
    );

    const activeRes = await page.request.get(
      '/api/v1/query-hints?status=active',
    );
    expect(activeRes.status()).toBe(200);
    const active = object(await activeRes.json());
    const activeLifecycle = rows(active.hints).filter(h =>
      h.database_name === 'testdb' &&
      String(h.hint_text).startsWith('codex lifecycle '),
    );
    expect(activeLifecycle).toHaveLength(1);
    expect(activeLifecycle[0].status).toBe('active');

    await page.goto('/#/query-hints');
    await expect(page.getByTestId('cases-page')).toBeVisible();
    await expect(page.getByRole('button', { name: 'Query Hints' }))
      .toHaveAttribute('aria-pressed', 'true');
    // Each issue card titles its hint (and repeats it as the reported
    // condition), so match the card headings.
    const title = (name: string) => page.getByRole('heading', { name, exact: true });
    await expect(title('Query hint active for query 910001')).toBeVisible();
    await expect(title('Query hint broken for query 910003')).toBeVisible();
    await expect(title('Query hint retired for query 910002')).not.toBeVisible();
  });
});
