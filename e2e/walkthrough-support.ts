import { APIRequestContext, APIResponse, expect, Page } from '@playwright/test';
import { createServer } from 'node:http';
import { randomUUID } from 'node:crypto';
import { execFileSync } from 'node:child_process';
import { fixturePgPort, fixtureTargets } from './fixture-targets';
import { login as loginForm } from './helpers';

export type Row = Record<string, unknown>;
export const adminEmail = process.env.PG_SAGE_ADMIN_EMAIL ?? 'admin@pg-sage.local';
export const adminPassword = process.env.PG_SAGE_ADMIN_PASS ?? '';
export const target = process.env.PG_SAGE_E2E_PROD_NAME ?? 'testdb';
export const secondTarget = process.env.PG_SAGE_E2E_STAGING_NAME ?? 'testdb2';
export const unique = () => `walkthrough-${randomUUID()}`;
export const path = (route: string) => `/api/v1${route}`;

export function object(value: unknown): Row {
  expect(value).not.toBeNull();
  expect(typeof value).toBe('object');
  expect(Array.isArray(value)).toBe(false);
  return value as Row;
}

export function rows(value: unknown): Row[] {
  expect(Array.isArray(value)).toBe(true);
  return (value as unknown[]).map(object);
}

export async function body(response: APIResponse, status = 200): Promise<Row> {
  expect(response.status(), await response.text()).toBe(status);
  return object(await response.json());
}

export const get = async (r: APIRequestContext, route: string) => body(await r.get(path(route)));
export const post = async (r: APIRequestContext, route: string, data: Row = {}, status = 200) =>
  body(await r.post(path(route), { data }), status);
export async function put(r: APIRequestContext, route: string, data: Row) {
  if (route.startsWith('/config/')) {
    const current = await get(r, route);
    data = { ...data, expected_generation: current.desired_generation };
  }
  return body(await r.put(path(route), { data }));
}

export async function apiLogin(r: APIRequestContext, email = adminEmail, password = adminPassword) {
  expect(password, 'PG_SAGE_ADMIN_PASS must be set; missing setup is a failure').not.toBe('');
  const user = await post(r, '/auth/login', { email, password });
  expect(user.email).toBe(email);
  return user;
}

export async function login(page: Page, email = adminEmail, password = adminPassword) {
  await loginForm(page, email, password);
  await expect(page.getByTestId('nav-inbox')).toBeVisible();
}

export async function open(page: Page, route: string, testId: string) {
  await page.goto(`/#/${route}`);
  await expect(page.getByTestId(testId)).toBeVisible();
}

export async function managed(r: APIRequestContext, name = target) {
  const databases = rows((await get(r, '/databases/managed')).databases);
  const database = databases.find(db => db.name === name);
  expect(database, `Required isolated fixture ${name} is missing`).toBeDefined();
  return database!;
}

export async function remove(r: APIRequestContext, route: string) {
  const response = await r.delete(path(route));
  expect(response.status(), await response.text()).toBe(200);
}

export async function withUser(
  r: APIRequestContext, role: string, run: (user: Row, password: string) => Promise<void>,
) {
  const password = `${randomUUID()}-Audit!`;
  const user = await post(r, '/users', { email: `${unique()}@test.local`, password, role }, 201);
  try { await run(user, password); } finally {
    await apiLogin(r);
    await remove(r, `/users/${user.id}`);
    expect(rows((await get(r, '/users')).users).some(u => u.id === user.id)).toBe(false);
  }
}

export async function withConfig(
  r: APIRequestContext, route: string, changes: Row, run: () => Promise<void>,
) {
  const before = object((await get(r, route)).config);
  try {
    await put(r, route, changes);
    const updated = object((await get(r, route)).config);
    for (const [key, value] of Object.entries(changes)) {
      const actual = object(updated[key]).value;
      if (key === 'llm.api_key') {
        expect(actual).not.toBe(value);
        expect(String(actual)).toMatch(/^\*+/);
      } else expect(actual).toBe(value);
    }
    await run();
  } finally {
    for (const key of Object.keys(changes)) {
      const entry = object(before[key]);
      if (entry.source === 'db_override' || entry.source === 'override'
          && route === '/config/global') {
        await put(r, route, { [key]: entry.value });
      } else {
        const current = await get(r, route);
        await remove(r, `${route}/${key}?expected_generation=${current.desired_generation}`);
      }
    }
    const restored = object((await get(r, route)).config);
    for (const key of Object.keys(changes)) expect(restored[key]).toEqual(before[key]);
  }
}

export async function localSink() {
  const received: Row[] = [];
  const server = createServer((req, res) => {
    let payload = '';
    req.setEncoding('utf8');
    req.on('data', chunk => { payload += chunk; });
    req.on('end', () => {
      received.push({ method: req.method, url: req.url, payload });
      res.writeHead(200, { 'Content-Type': 'application/json' });
      res.end(JSON.stringify({ data: [{ id: 'local-audit-model' }] }));
    });
  });
  await new Promise<void>(resolve => server.listen(0, '127.0.0.1', resolve));
  const address = server.address();
  if (!address || typeof address === 'string') throw new Error('Local sink did not bind');
  return {
    url: `http://127.0.0.1:${address.port}`, received,
    close: () => new Promise<void>((resolve, reject) => {
      server.close(error => error ? reject(error) : resolve());
      server.closeAllConnections();
    }),
  };
}

async function createNotificationRule(
  page: Page, r: APIRequestContext, channelId: unknown, name: string,
) {
  await page.getByTestId('notifications-tab-rules').click();
  await page.getByTestId('add-rule-channel').selectOption(String(channelId));
  await page.getByTestId('add-rule-event').selectOption('finding_critical');
  await page.getByTestId('add-rule-severity').selectOption('critical');
  const created = await registrationClick(page, 'POST', '/notifications/rules',
    () => page.getByTestId('add-rule-submit').click());
  expect(created.status()).toBe(201);
  const rule = object(await created.json());
  expect(rule).toMatchObject({
    channel_id: channelId, event: 'finding_critical', min_severity: 'critical',
  });
  expect(rule.id).toBeGreaterThan(0);
  const row = page.getByTestId('rule-row').filter({ hasText: name })
    .filter({ hasText: 'An urgent issue' });
  await expect(row).toHaveCount(1);
  await expect(row.getByRole('cell', { name: 'Critical only', exact: true })).toBeVisible();
  await expect(row.getByTestId('rule-toggle-button')).toHaveAttribute('aria-pressed', 'true');
  // New channels also get automatic rules. Change only the rule just created.
  await put(r, `/notifications/rules/${rule.id}`, { enabled: false });
  const updated = rows((await get(r, '/notifications/rules')).rules).find(v => v.id === rule.id);
  expect(updated).toMatchObject({ ...rule, enabled: false });
  return rule.id;
}

export async function notificationLifecycle(page: Page, r: APIRequestContext) {
  const sink = await localSink();
  const name = unique();
  let channelId: unknown;
  let ruleId: unknown;
  try {
    await open(page, 'notifications', 'notifications-tab-channels');
    await page.getByTestId('add-channel-name').fill(name);
    await page.getByTestId('add-channel-type').selectOption('slack');
    await page.getByTestId('add-channel-webhook-url').fill(`${sink.url}/slack`);
    await page.getByTestId('add-channel-submit').click();
    await expect(page.getByTestId('channels-table')).toContainText(name);
    channelId = rows((await get(r, '/notifications/channels')).channels)
      .find(channel => channel.name === name)?.id;
    expect(channelId).toBeDefined();
    ruleId = await createNotificationRule(page, r, channelId, name);
    await put(r, `/notifications/channels/${channelId}`, { name: `${name}-edited`, enabled: true });
    const channel = rows((await get(r, '/notifications/channels')).channels)
      .find(v => v.id === channelId);
    expect(channel?.name).toBe(`${name}-edited`);
    // The initial connection check may already have sent a test. Verify this delivery.
    const before = sink.received.length;
    await post(r, `/notifications/channels/${channelId}/test`);
    const receipt = () => sink.received.slice(before).find(v =>
      v.url === '/slack' && v.method === 'POST' && String(v.payload).includes(`${name}-edited`));
    await expect.poll(receipt).toBeDefined();
    const sent = object(JSON.parse(String(receipt()?.payload)));
    expect(sent.text).toContain('pg_sage test notification');
    expect(rows(sent.blocks).length).toBeGreaterThan(0);
    await page.getByTestId('notifications-tab-log').click();
    await expect(page.getByTestId('notifications-tab-log')).toBeVisible();
  } finally {
    if (ruleId !== undefined) await remove(r, `/notifications/rules/${ruleId}`);
    if (channelId !== undefined) await remove(r, `/notifications/channels/${channelId}`);
    await sink.close();
    expect(rows((await get(r, '/notifications/channels')).channels)
      .some(v => v.id === channelId)).toBe(false);
  }
}

// Watch only (observation, manual): the add-database form's default autonomy.
export const databaseInput = () => ({
  name: unique(), host: '127.0.0.1', port: fixturePgPort,
  database_name: fixtureTargets[0].db, username: 'postgres', password: 'postgres',
  sslmode: 'disable', trust_level: 'observation', execution_mode: 'manual',
});

export async function fillDatabase(page: Page, input: ReturnType<typeof databaseInput>) {
  for (const [testId, value] of [
    ['name', input.name], ['host', input.host], ['port', input.port],
    ['database', input.database_name], ['username', input.username], ['password', input.password],
  ]) await page.getByTestId(`db-${testId}`).fill(String(value));
  await page.getByTestId('db-sslmode').selectOption(input.sslmode);
}

// A single missing network event must leave enough time to remove the
// disposable registration and keep the next fleet assertions independent.
async function registrationClick(page: Page, method: string, route: string,
  click: () => Promise<void>) {
  const [response] = await Promise.all([
    page.waitForResponse(res => res.request().method() === method
      && new URL(res.url()).pathname === path(route), { timeout: 10_000 }),
    click(),
  ]);
  return response;
}

async function checkAdminPreview(page: Page) {
  const preview = await registrationClick(page, 'POST', '/databases/managed/test-connection',
    () => page.getByTestId('db-test-connection').click());
  expect(preview.status()).toBe(200);
  expect(await preview.json()).toMatchObject({
    ok: true, status: 'ok', pg_version: expect.stringContaining('PostgreSQL'),
  });
  await expect(page.getByTestId('db-form')).toContainText('Connected - PostgreSQL');
}

export async function checkSavedConnection(r: APIRequestContext, id: unknown) {
  const connection = await body(await r.post(path(`/databases/managed/${id}/test`), {
    headers: { 'Content-Type': 'application/json' },
  }));
  expect(connection.status, String(connection.reason)).toBe('ok');
  expect(connection.ok).toBe(true);
  expect(String(connection.pg_version)).toContain('PostgreSQL');
  expect(Array.isArray(connection.extensions)).toBe(true);
}

export async function databaseLifecycle(page: Page, r: APIRequestContext) {
  page.setDefaultTimeout(10_000);
  const input = databaseInput();
  let id: unknown;
  try {
    await open(page, 'manage-databases', 'add-database-button');
    await page.getByTestId('add-database-button').click();
    await fillDatabase(page, input);
    await checkAdminPreview(page);
    // Record the new fixture before the first UI assertion so even a stale
    // inventory page cannot leave a fourth active database in later checks.
    const receipt = await registrationClick(page, 'POST', '/databases/managed',
      () => page.getByTestId('db-save-button').click());
    expect(receipt.status()).toBe(202);
    const registration = object(await receipt.json());
    expect(registration).toMatchObject({ name: input.name, phase: 'preparing' });
    id = registration.id;
    const row = page.getByTestId('db-row').filter({ hasText: input.name });
    await expect(row).toBeVisible();
    const created = await managed(r, input.name);
    expect(created.id).toBe(id);
    expect(created.trust_level).toBe(input.trust_level);
    expect(created.execution_mode).toBe(input.execution_mode);
    await checkSavedConnection(r, id);
    await expect(row.getByTestId('db-edit-button')).toBeVisible();
    await row.getByTestId('db-edit-button').click();
    await expect(page.getByTestId('db-name')).toHaveValue(input.name);
    await expect(page.getByTestId('db-password')).toHaveValue('');
    await page.getByTestId('db-cancel-button').click();
    await verifyReviewedRemoval(page, r, input, created);
    await expect(row).toHaveCount(0);
    expect(rows((await get(r, '/databases/managed')).databases).some(v => v.id === id)).toBe(false);
    id = undefined;
    const recreated = await post(r, '/databases/managed', input, 202);
    expect(recreated.phase).toBe('preparing');
    id = recreated.id;
    expect((await managed(r, input.name)).name).toBe(input.name);
  } finally {
    // The registration can already exist even if its response was lost.
    const inventory = rows((await get(r, '/databases/managed')).databases);
    const owned = inventory.find(db => db.name === input.name);
    if (owned) {
      if (id !== undefined) expect(owned.id).toBe(id);
      await remove(r, `/databases/managed/${owned.id}`);
    }
  }
}

export function seedQueryWorkload() {
  const fixture = fixtureTargets.find(db => db.name === target);
  if (!fixture) throw new Error('Query workload requires an explicit disposable fixture');
  // Twice: the collector admits the top statements by total time, pg_sage's
  // own included (they fill that arm on an idle target), and application
  // statements with two or more calls by mean time (collection-07). A
  // single cheap call is ranked out of both.
  const probe = 'SELECT count(*) FROM generate_series(1,300) AS walkthrough_query_probe(id)';
  const result = execFileSync('docker', ['exec', fixture.container, 'psql', '-U', 'postgres',
    '-d', fixture.db, '-At', '-c', probe, '-c', probe],
  { encoding: 'utf8' });
  expect(result.trim().split('\n').map(line => line.trim())).toEqual(['300', '300']);
}

export function seedSequenceWorkload() {
  const fixture = fixtureTargets.find(db => db.name === target);
  if (!fixture) throw new Error('Sequence workload requires an explicit disposable fixture');
  // The collector intentionally persists null when there are no called user
  // sequences. Seed a real used sequence for this populated-snapshot scenario.
  execFileSync('docker', ['exec', fixture.container, 'psql', '-U', 'postgres',
    '-d', fixture.db, '-v', 'ON_ERROR_STOP=1', '-At', '-c',
    'CREATE SEQUENCE IF NOT EXISTS public.walkthrough_sequence_probe MAXVALUE 10000; '
      + "SELECT nextval('public.walkthrough_sequence_probe')"],
  { encoding: 'utf8' });
}

async function verifyDatabaseEdit(
  r: APIRequestContext, id: unknown, input: ReturnType<typeof databaseInput>,
) {
  const rejected = await r.put(path(`/databases/managed/${id}`), {
    data: { ...input, trust_level: 'advisory' },
  });
  expect(rejected.status()).toBe(400);
  expect(String(object(await rejected.json()).error)).toContain('database Settings');
  const edit = await body(await r.put(path(`/databases/managed/${id}`), {
    data: { ...input, max_connections: 3 },
  }), 202);
  expect(edit).toMatchObject({ id, phase: 'preparing', max_connections: 3 });
  expect((await get(r, `/databases/managed/${id}`)).max_connections).toBe(3);
}

async function verifyReviewedRemoval(
  page: Page, r: APIRequestContext, input: ReturnType<typeof databaseInput>, created: Row,
) {
  const row = page.getByTestId('db-row').filter({ hasText: input.name });
  const dialog = page.getByRole('dialog', { name: 'Remove from Fleet?' });
  const route = `/databases/managed/${created.id}`;
  const attempt = async (key: unknown, status: number) => {
    expect(key).toMatch(/^[0-9a-f]{64}$/);
    const receipt = await registrationClick(page, 'DELETE', route,
      () => dialog.getByTestId('delete-confirm-yes').click());
    expect(receipt.request().headers()['if-match']).toBe(`"${key}"`);
    expect(receipt.status()).toBe(status);
    if (status === 412) {
      // The app handles a stale registration from its status. Chromium can discard
      // that unread body. TestRemovalRequiresSameEndpointAndRevision checks its JSON.
      expect(receipt.headers()['content-type']).toContain('application/json');
      return;
    }
    return object(await receipt.json());
  };
  // Pin the reviewed target first so the other administrator's edit is always later.
  await row.getByTestId('db-delete-button').click();
  await expect(dialog).toContainText(input.name);
  await expect(dialog).toContainText(`${input.host}:${input.port}/${input.database_name}`);
  await verifyDatabaseEdit(r, created.id, input);
  await attempt(created.removal_key, 412);
  await expect(dialog.getByRole('alert')).toContainText('Registration changed');
  await expect(dialog.getByTestId('delete-confirm-yes')).toHaveCount(0);
  const current = await managed(r, input.name);
  expect(current.id).toBe(created.id);
  expect(current.max_connections).toBe(3);
  expect(current.removal_key).not.toBe(created.removal_key);
  const inventory = await registrationClick(page, 'GET', '/databases/managed',
    () => dialog.getByRole('button', { name: 'Refresh Fleet' }).click());
  expect(inventory.status()).toBe(200);
  const listed = rows(object(await inventory.json()).databases).find(db => db.id === created.id);
  expect(listed?.removal_key).toBe(current.removal_key);
  await expect(dialog).toHaveCount(0);
  await row.getByTestId('db-delete-button').click();
  await expect(dialog).toContainText(input.name);
  const receipt = await attempt(current.removal_key, 200);
  expect(receipt).toEqual({ ok: true, id: current.id });
}
