import { execFileSync } from 'child_process';
import { expect, type Page } from '@playwright/test';
import { fixtureTargets } from './fixture-targets';

function disposableTarget(database: string) {
  if (process.env.PG_SAGE_E2E_FIXTURE !== 'full-surface') {
    throw new Error('Action fixtures require the disposable full-surface environment');
  }
  const target = fixtureTargets.find((item) => item.name === database);
  if (!target) throw new Error(`Unknown disposable fixture: ${database}`);
  return target;
}

export function fixtureSQL(
  database: string,
  sql: string,
  values: Record<string, string> = {},
): string {
  const target = disposableTarget(database);
  const args = Object.entries(values).map(([name, value]) => `--set=${name}=${value}`);
  return execFileSync('docker', [
    'exec', '-i', target.container, 'psql', '-X', '-v', 'ON_ERROR_STOP=1',
    '-U', 'postgres', '-d', target.db, '-qAt', ...args, '-f', '-',
  ], { input: sql, encoding: 'utf8', stdio: ['pipe', 'pipe', 'pipe'] }).trim();
}

export type WorkflowCase = 'approve' | 'reject' | 'events' | 'stale' | 'unknown';

export function workflowProposal(kind: WorkflowCase) {
  const create = kind === 'approve' || kind === 'stale';
  const database = kind === 'reject' ? 'health_test' : kind === 'stale' ? 'testdb2' : 'testdb';
  // Match the concurrent-index executor contracts. Only the negative case has unknown risk.
  return {
    database,
    identity: `e2e_workflow_${kind}`,
    risk: kind === 'unknown' ? 'low' : 'moderate',
    action: create ? 'create_index_concurrently' : 'drop_unused_index',
    sql: create
      ? 'CREATE INDEX CONCURRENTLY e2e_workflow_idx ON public.e2e_workflow_orders (customer_id)'
      : 'DROP INDEX CONCURRENTLY public.e2e_workflow_reject_idx',
  };
}

// Queue a proposal only. Execution, verification and the decision record belong to the sidecar.
export function seedAction(kind: WorkflowCase): number {
  const proposal = workflowProposal(kind);
  const id = fixtureSQL(proposal.database, String.raw`
    BEGIN;
    CREATE TABLE IF NOT EXISTS public.e2e_workflow_orders (id integer, customer_id integer);
    \if :reset_create
      DROP INDEX IF EXISTS public.e2e_workflow_idx;
    \endif
    CREATE INDEX IF NOT EXISTS e2e_workflow_reject_idx
      ON public.e2e_workflow_orders (id);
    UPDATE sage.action_queue SET status = 'rejected'
      WHERE status = 'pending' AND identity_key = :'identity';
    UPDATE sage.findings SET status = 'resolved', resolved_at = now()
      WHERE status = 'open' AND object_identifier = :'identity';
    WITH finding AS (
      INSERT INTO sage.findings
        (category, severity, title, detail, object_type, object_identifier, recommended_sql)
      VALUES ('e2e_workflow', 'info', 'Browser action fixture', '{}', 'table',
        :'identity', :'sql') RETURNING id
    ) INSERT INTO sage.action_queue
      (finding_id, proposed_sql, action_risk, action_type, identity_key)
      SELECT id, :'sql', :'risk', :'action', :'identity'
      FROM finding RETURNING id;
    COMMIT;
  `, { ...proposal, reset_create: String(kind === 'approve' || kind === 'stale') });
  if (!/^[1-9]\d*$/.test(id) || !Number.isSafeInteger(Number(id))) {
    throw new Error(`Missing or invalid queue ID for ${kind}`);
  }
  return Number(id);
}

// Retire only this test's pending proposal. Never overwrite an actual decision.
export function retireProposal(kind: WorkflowCase, id: number) {
  const proposal = workflowProposal(kind);
  const pending = fixtureSQL(proposal.database, `
    WITH retired AS (
      UPDATE sage.action_queue SET status = 'rejected'
      WHERE id = :'queue' AND identity_key = :'identity' AND status = 'pending'
      RETURNING finding_id
    )
    UPDATE sage.findings SET status = 'resolved', resolved_at = now()
    WHERE id IN (SELECT finding_id FROM retired) AND object_identifier = :'identity';
    SELECT count(*) FROM sage.action_queue WHERE id = :'queue' AND status = 'pending';
  `, { queue: String(id), identity: proposal.identity });
  expect(pending, `pending proposal #${id} on ${proposal.database}`).toBe('0');
}

type Permission = {
  level: 'watch' | 'ask';
  version: number;
  registration_key: string;
};

async function assertPolicy(page: Page, name: string) {
  const managed = await page.request.get('/api/v1/databases/managed');
  expect(managed.status()).toBe(200);
  const db = (await managed.json()).databases.find((d: { name: string }) => d.name === name);
  expect(db?.trust_level, name).toBe('observation');
  expect(db?.execution_mode, name).toBe('approval');
  const res = await page.request.get(`/api/v1/config/databases/${db.id}`);
  expect(res.status()).toBe(200);
  const { config } = await res.json();
  expect(config['trust.level'].value).toBe('observation');
  expect(config.execution_mode.value).toBe('approval');
}

async function assertFleetTrust(page: Page, name: string, trust: 'observation' | 'advisory') {
  const res = await page.request.get('/api/v1/databases');
  expect(res.status()).toBe(200);
  const db = (await res.json()).databases.find((d: { name: string }) => d.name === name);
  expect(db?.status?.trust_level, name).toBe(trust);
}

// A legacy trust change does not unlock Watch. Bind both writes to this registration
// and version so teardown cannot grant access or overwrite another operator's choice.
export async function prepareApproval(page: Page, name: string) {
  disposableTarget(name);
  const path = `/api/v1/databases/${encodeURIComponent(name)}/permission`;
  async function read(): Promise<Permission> {
    const res = await page.request.get(path);
    expect(res.status()).toBe(200);
    const permission = await res.json();
    expect(permission).toMatchObject({ database: name, read_only: false, executor_enabled: true });
    expect(permission.registration_key).toMatch(/\S/);
    expect(permission.version).toBeGreaterThan(0);
    return permission;
  }
  await assertPolicy(page, name);
  const before = await read();
  expect(before.level).toBe('watch');
  await assertFleetTrust(page, name, 'observation');
  const { version, registration_key } = before;
  async function write(level: Permission['level'], current: number) {
    const res = await page.request.put(path, {
      data: { level, version: current, registration_key }, timeout: 7_000,
    });
    expect(res.status()).toBe(200);
    const saved = { level, version: current + 1, registration_key };
    expect(await res.json()).toMatchObject({ database: name, ...saved });
    expect(await read()).toMatchObject(saved);
    await assertFleetTrust(page, name, level === 'ask' ? 'advisory' : 'observation');
  }
  return {
    ask: () => write('ask', version),
    restore: async () => {
      const current = await read();
      if (current.level === 'ask') {
        expect(current).toMatchObject({ registration_key, version: version + 1 });
        await write('watch', current.version);
      } else {
        expect(current).toMatchObject({ level: 'watch', version, registration_key });
        await assertFleetTrust(page, name, 'observation');
      }
      await assertPolicy(page, name);
    },
  };
}
