import { test as base, expect, type Locator, type Page, type Request } from '@playwright/test';
import { login, getConsoleErrors } from './helpers';
import {
  fixtureSQL, prepareApproval, retireProposal, seedAction, workflowProposal, type WorkflowCase,
} from './action-fixtures';

const ADMIN_EMAIL = process.env.PG_SAGE_ADMIN_EMAIL || 'admin@pg-sage.local';
const ADMIN_PASS = process.env.PG_SAGE_ADMIN_PASS || 'admin';

type PendingAction = {
  id: number | string;
  database_name: string;
  finding_id: number | string;
  proposed_sql: string;
  action_type: string;
  status: string;
};

type Finding = {
  id: number | string;
  action_log_id?: number | string | null;
};

type ActionLogEntry = {
  record_kind: string;
  id: number | string;
  finding_id?: number | string | null;
  outcome?: string;
  verification_verdict?: string;
  sql_executed?: string;
};

async function fetchPending(page: Page): Promise<PendingAction[]> {
  const res = await page.request.get('/api/v1/actions/pending');
  expect(res.status()).toBe(200);
  const json = await res.json();
  expect(json.errors).toEqual([]);
  expect(Array.isArray(json.pending)).toBe(true);
  return json.pending;
}

async function pendingAction(page: Page, kind: WorkflowCase, id: number) {
  const proposal = workflowProposal(kind);
  const pending = (await fetchPending(page)).filter((action) =>
    Number(action.id) === id && action.database_name === proposal.database,
  );
  expect(pending).toHaveLength(1);
  const [target] = pending;
  expect(target).toMatchObject({
    proposed_sql: proposal.sql, action_type: proposal.action,
    action_risk: proposal.risk, status: 'pending',
  });
  expect(Number(target.finding_id)).toBeGreaterThan(0);
  return target;
}

async function rowForAction(page: Page, action: PendingAction, invalid = false) {
  // Refresh the policy read at sign-in after changing the fixture's permission.
  await page.goto('/#/actions');
  await page.reload();
  await page.getByTestId('actions-tab-pending').click();
  // An unknown risk forces the table fallback. Valid requests default to cards.
  if (!invalid) {
    await page.getByRole('button', { name: 'Table view', exact: true }).click();
  }
  const row = page.getByTestId('pending-actions-table').locator('tbody tr')
    .filter({ has: page.locator(`td:text-is("${action.database_name}")`) })
    .filter({ has: page.locator(`td:text-is("${action.finding_id}")`) });
  await expect(row).toHaveCount(1);
  return row;
}

function cardURL(target: PendingAction, verb = '') {
  const suffix = verb ? `/${verb}` : '';
  const db = encodeURIComponent(target.database_name);
  return `/api/v1/approvals/${target.id}${suffix}?database=${db}`;
}

function decisionWrites(page: Page): Request[] {
  const writes: Request[] = [];
  page.on('request', request => {
    if (request.method() === 'POST' && /^\/api\/v1\/(actions|approvals)\//.test(
      new URL(request.url()).pathname,
    )) writes.push(request);
  });
  return writes;
}

async function review(page: Page, target: PendingAction, verb: 'approve' | 'reject') {
  const writes = decisionWrites(page);
  const row = await rowForAction(page, target);
  const button = row.getByTestId(`${verb}-button`);
  await expect(button, `${target.database_name} #${target.id} must allow ${verb}`).toBeEnabled();
  const [response] = await Promise.all([
    page.waitForResponse(r => r.request().method() === 'GET' &&
      r.url() === new URL(cardURL(target), page.url()).href),
    button.click(),
  ]);
  expect(response.status()).toBe(200);
  const { card, eligible } = await response.json();
  expect(card).toMatchObject({
    database: target.database_name, queue_id: Number(target.id), status: 'pending',
    action_type: target.action_type, sql: target.proposed_sql, risk: { tier: 'moderate' },
    finding: { id: Number(target.finding_id) },
  });
  expect(card.card_hash).toMatch(/^[a-f0-9]{64}$/);
  if (verb === 'approve') {
    expect(eligible).toBe(true);
    const dialog = page.getByTestId('pending-review');
    await expect(dialog).toBeVisible();
    await expect(dialog).toContainText(`Review request #${target.id}`);
    await expect(dialog.getByTestId('pending-review-database')).toContainText(target.database_name);
    await expect(dialog.getByTestId('pending-review-risk')).toContainText('Moderate');
    await expect(dialog.getByTestId('pending-review-sql')).toContainText(target.proposed_sql);
  } else {
    await expect(row.getByLabel('Reason for rejection')).toBeVisible();
    await expect(row).toContainText(`${target.database_name} · request #${target.id}`);
  }
  expect(writes).toHaveLength(0);
  return { target, row, verb, writes, hash: String(card.card_hash) };
}

async function decide(
  page: Page,
  reviewed: Awaited<ReturnType<typeof review>>,
  confirm: Locator,
  reason?: string,
) {
  const { target, verb, writes, hash } = reviewed;
  const url = new URL(cardURL(target, verb), page.url()).href;
  expect(writes).toHaveLength(0);
  const [response] = await Promise.all([
    page.waitForResponse(r => r.request().method() === 'POST' && r.url() === url),
    confirm.click(),
  ]);
  expect(verb === 'approve' ? [200, 202] : [200]).toContain(response.status());
  const started = response.status() === 202;
  expect(writes.map(r => r.url())).toEqual([url]);
  expect(response.request().postDataJSON()).toEqual(
    reason ? { card_hash: hash, reason } : { card_hash: hash },
  );
  const receipt = await response.json();
  expect(receipt).toMatchObject({
    ok: true, database: target.database_name, queue_id: Number(target.id),
    status: started ? 'executing' : verb === 'approve' ? 'approved' : 'rejected',
  });
  const pending = await fetchPending(page);
  expect(pending.filter(a => String(a.id) === String(target.id) &&
    a.database_name === target.database_name)).toHaveLength(0);
  if (started) {
    expect(receipt).toMatchObject({
      id: Number(target.id), run_state: 'running', execution_started: true,
    });
    expect(receipt.executed).toBeUndefined();
    return completedChange(page, target);
  }
  if (verb === 'approve') {
    await expect(page.locator('main').getByText(
      /^Approved and executed; verification: /,
    )).toBeVisible();
  }
  return receipt;
}

// A 202 is only an acknowledgement. Require the browser's terminal status and the
// database-scoped change record to agree before checking the index and action log.
async function completedChange(page: Page, target: PendingAction) {
  const id = Number(target.id);
  const database = target.database_name;
  const panel = page.getByRole('region', { name: 'Approved changes' });
  const label = 'Done, cannot be measured';
  await expect(panel.getByRole('status')).toHaveText(
    `Change #${id} on ${database} · ${label}`, { timeout: 15_000 },
  );
  const res = await page.request.get(`/api/v1/changes/${id}`, { params: { database } });
  expect(res.status()).toBe(200);
  const receipt = await res.json();
  expect(receipt).toMatchObject({
    database, id, queue_id: id, ok: true, status: 'executed', executed: true,
    run_state: 'done', result_state: 'not_measurable', label,
  });
  await expect(panel.getByRole('link', { name: 'Open Changes' })).toHaveAttribute(
    'href', `#/changes?action=${receipt.action_log_id}&database=${database}`,
  );
  return receipt;
}

async function finding(page: Page, target: PendingAction, status: 'open' | 'resolved') {
  const res = await page.request.get('/api/v1/findings', {
    params: { status, database: target.database_name, limit: 200 },
  });
  expect(res.status()).toBe(200);
  const findings: Finding[] = (await res.json()).findings;
  return findings.filter(f => Number(f.id) === Number(target.finding_id));
}

async function checkResolved(page: Page, target: PendingAction, logId: number) {
  const [open, resolved] = await Promise.all([
    finding(page, target, 'open'), finding(page, target, 'resolved'),
  ]);
  expect(open, 'approved issue must stay closed').toHaveLength(0);
  expect(resolved).toHaveLength(1);
  expect(Number(resolved[0].action_log_id)).toBe(logId);
}

async function analyzerRun(page: Page, name: string): Promise<number> {
  const res = await page.request.get('/api/v1/databases');
  expect(res.status()).toBe(200);
  const db = (await res.json()).databases.find((item: { name: string }) => item.name === name);
  const timestamp = Date.parse(db.status.analyzer_last_run);
  expect(timestamp).toBeGreaterThan(0);
  return timestamp;
}

async function checkExecuted(page: Page, target: PendingAction, logId: number) {
  const res = await page.request.get('/api/v1/actions', {
    params: { database: target.database_name, limit: 100 },
  });
  expect(res.status()).toBe(200);
  const log: ActionLogEntry[] = (await res.json()).actions;
  const entries = log.filter(a => a.record_kind === 'executed' && Number(a.id) === logId);
  expect(entries, 'approval must identify one executed action').toHaveLength(1);
  const [entry] = entries;
  expect(Number(entry.finding_id)).toBe(Number(target.finding_id));
  // No prediction or workload is seeded. Successful DDL earns no performance credit.
  expect(entry.outcome).toBe('unverifiable');
  expect(entry.verification_verdict).toBe('unverifiable');
  expect(entry.sql_executed).toContain(target.proposed_sql);
  await checkResolved(page, target, logId);
  const before = await analyzerRun(page, target.database_name);
  await page.reload();
  await expect.poll(() => analyzerRun(page, target.database_name), {
    timeout: 30_000, intervals: [1000, 2000, 3000],
  }).toBeGreaterThan(before);
  await checkResolved(page, target, logId);
}

type Proposal = (kind: Exclude<WorkflowCase, 'events'>) => Promise<PendingAction>;

// Playwright gives test-scoped fixture teardown a fresh timeout even when the test
// body times out. Its page dependency stays alive until permission restoration ends.
const test = base.extend<{ proposal: Proposal }>({
  proposal: async ({ page }, use) => {
    const owned: {
      permission?: Awaited<ReturnType<typeof prepareApproval>>;
      seeded?: { kind: WorkflowCase; id: number };
    } = {};
    try {
      await use(async kind => {
        if (owned.seeded) throw new Error('Each workflow owns one proposal');
        if (kind === 'approve' || kind === 'stale') {
          const name = workflowProposal(kind).database;
          owned.permission = await prepareApproval(page, name);
          await owned.permission.ask();
        }
        const id = seedAction(kind);
        owned.seeded = { kind, id };
        return pendingAction(page, kind, id);
      });
    } finally {
      try {
        await owned.permission?.restore();
      } finally {
        if (owned.seeded) retireProposal(owned.seeded.kind, owned.seeded.id);
      }
    }
  },
});

let consoleErrors: string[];
test.beforeEach(async ({ page }) => {
  consoleErrors = getConsoleErrors(page);
  await login(page, ADMIN_EMAIL, ADMIN_PASS);
});

test.afterEach(async () => {
  expect(consoleErrors).toEqual([]);
});

test('rejects a pending action from the UI and removes it from pending',
  async ({ page, proposal }) => {
    const target = await proposal('reject');
    const reviewed = await review(page, target, 'reject');
    const confirm = reviewed.row.getByRole('button', { name: 'Confirm Reject' });
    const reason = reviewed.row.getByLabel('Reason for rejection');
    await reason.fill('   ');
    await expect(confirm).toBeDisabled();
    await reason.fill('  e2e reject workflow  ');
    await decide(page, reviewed, confirm, 'e2e reject workflow');
    await expect(page.locator('main').getByText(`Action ${target.id} rejected`)).toBeVisible();
    expect(fixtureSQL('health_test', `
      SELECT status, reason, to_regclass('public.e2e_workflow_reject_idx') IS NOT NULL
      FROM sage.action_queue WHERE id = :'queue';
    `, { queue: String(target.id) })).toBe('rejected|e2e reject workflow|t');
    expect(reviewed.writes).toHaveLength(1);
  });

test('approves a pending create-index action and keeps it resolved after refresh',
  async ({ page, proposal }) => {
    test.setTimeout(60_000);
    const target = await proposal('approve');
    const reviewed = await review(page, target, 'approve');
    expect(fixtureSQL('testdb', `
      SELECT to_regclass('public.e2e_workflow_idx') IS NULL;
    `)).toBe('t');
    const confirm = page.getByRole('dialog').getByRole('button', { name: 'Approve and run' });
    const receipt = await decide(page, reviewed, confirm);
    expect(receipt.executed).toBe(true);
    expect(receipt.action_log_id).toBeGreaterThan(0);
    expect(fixtureSQL('testdb', `
      SELECT indisvalid AND indisready FROM pg_index
      WHERE indexrelid = 'public.e2e_workflow_idx'::regclass;
    `)).toBe('t');
    await checkExecuted(page, target, receipt.action_log_id);
    expect(reviewed.writes).toHaveLength(1);
  });

test('cancel sends nothing and a concurrent SQL revision invalidates the old review',
  async ({ page, proposal }) => {
    const target = await proposal('stale');
    const id = Number(target.id);
    const reviewed = await review(page, target, 'approve');
    await page.keyboard.press('Escape');
    await expect(page.getByTestId('pending-review')).toHaveCount(0);
    await expect(reviewed.row.getByTestId('approve-button')).toBeFocused();
    expect(reviewed.writes).toHaveLength(0);
    const sql = target.proposed_sql.replace('workflow_idx', 'workflow_changed_idx');
    const vars = { queue: String(id), sql };
    expect(fixtureSQL('testdb2', `
      UPDATE sage.action_queue SET proposed_sql = :'sql'
      WHERE id = :'queue' AND status = 'pending' AND identity_key = 'e2e_workflow_stale'
      RETURNING id;
    `, vars)).toBe(String(id));
    // A second client still holds the earlier review. Exercise the real HTTP conflict.
    const stale = await page.request.post(cardURL(target, 'approve'), {
      data: { card_hash: reviewed.hash },
    });
    expect(stale.status()).toBe(409);
    expect(await stale.json()).toMatchObject({ code: 'content_changed' });
    const fresh = await page.request.get(cardURL(target));
    expect(fresh.status()).toBe(200);
    const { card } = await fresh.json();
    expect(card.sql).toBe(sql);
    expect(card.card_hash).toMatch(/^[a-f0-9]{64}$/);
    expect(card.card_hash).not.toBe(reviewed.hash);
    expect(fixtureSQL('testdb2', `
      SELECT q.status, to_regclass('public.e2e_workflow_idx') IS NULL,
        to_regclass('public.e2e_workflow_changed_idx') IS NULL,
        NOT EXISTS (SELECT 1 FROM sage.action_log l WHERE l.finding_id = q.finding_id)
      FROM sage.action_queue q WHERE q.id = :'queue' AND q.proposed_sql = :'sql';
    `, vars)).toBe('pending|t|t|t');
  });

test('an unknown stored risk cannot be approved or rejected', async ({ page, proposal }) => {
  const target = await proposal('unknown');
  const id = Number(target.id);
  const writes = decisionWrites(page);
  const row = await rowForAction(page, target, true);
  await expect(row).toContainText('The risk level is unknown.');
  await expect(row.getByTestId('approve-button')).toBeDisabled();
  await expect(row.getByTestId('reject-button')).toBeDisabled();
  expect(writes).toHaveLength(0);
  expect((await pendingAction(page, 'unknown', id)).finding_id).toBe(target.finding_id);
});
