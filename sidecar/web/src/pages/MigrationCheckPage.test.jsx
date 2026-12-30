import { afterEach, expect, it, vi } from 'vitest'
import { act, fireEvent, render, screen } from '@testing-library/react'
import { MigrationCheckPage } from './MigrationCheckPage'

// Exercise the real page and API client. Hosted checks cover the actual catalog and queue.
const database = 'shop-east'
const databases = [{ name: database }, { name: 'copy' }]
const sql = '\nALTER TABLE sales.ledger\n  VALIDATE CONSTRAINT positive;\n'
const proof = '7a'.repeat(32)
const limit = 16 * 1024 * 1024
const target = 'ALTER TABLE "sales"."ledger" VALIDATE CONSTRAINT "positive"'
const validation = { state: 'pending', target, column: 'order_id', bytes: 8192, proof }
const row = {
  index: 1, status: 'known', verdict: 'review', validation,
  statement: 'ALTER TABLE sales.ledger VALIDATE CONSTRAINT positive',
  note: 'Validation is pending.',
  hazards: [{ rule_id: 'ddl_validate_constraint', size_known: true,
    description: 'Existing rows might violate the constraint.' }],
}
const report = {
  requested_database: database, static: false, pg_version: 190000,
  statements: [row], verdict: 'review',
}
const receipt = { database, queue_id: 37 }
const request = { name: 'Request validation' }
const link = { name: 'Review in Changes' }

afterEach(() => {
  vi.useRealTimers()
  vi.unstubAllGlobals()
})

function edit(value) {
  fireEvent.change(screen.getByRole('textbox'), { target: { value } })
}

function choose(value) {
  fireEvent.change(screen.getByRole('combobox'), { target: { value } })
}

function check() {
  fireEvent.click(screen.getByRole('button', { name: 'Check it' }))
}

function page(inventory = databases) {
  return <MigrationCheckPage database={database} databases={inventory} />
}

function start(result = report) {
  const send = vi.fn().mockResolvedValueOnce(Response.json(result))
  vi.stubGlobal('fetch', send)
  const { rerender } = render(page())
  edit(sql)
  check()
  return { send, rerender }
}

async function ready(result = report) {
  const view = start(result)
  await screen.findByRole('listitem')
  const button = screen.getByRole('button', request)
  expect(button).toBeEnabled()
  return { ...view, button }
}

function noProposal() {
  expect(screen.queryByRole('button', request)).toBeNull()
  expect(screen.queryByRole('link', link)).toBeNull()
}

function withValidation(fields) {
  return { ...report, statements: [{ ...row, validation: { ...validation, ...fields } }] }
}

it.each([[180007, 0], [190000, limit]])(
  'requires an explicit request on %i with a %i byte table', async (pg_version, bytes) => {
    const { send, button } = await ready({ ...withValidation({ bytes }), pg_version })
    expect(screen.getByRole('textbox')).toHaveValue(sql)
    expect(send).toHaveBeenCalledTimes(1)
    expect(send.mock.calls[0][0]).toBe('/api/v1/migrations/lint')
    expect(JSON.parse(send.mock.calls[0][1].body)).toEqual({ database, sql })
    expect(screen.getByText(target)).toBeVisible()
    expect(document.body).toHaveTextContent(validation.column)
    expect(document.body).toHaveTextContent(row.note)
    expect(document.body).toHaveTextContent(row.hazards[0].description)
    expect(document.body).toHaveTextContent(/NOT NULL/i)
    expect(document.body).toHaveTextContent(/scan/i)
    expect(document.body).toHaveTextContent(/no wait|without waiting|does not wait|nowait/i)
    expect(document.body).toHaveTextContent(/1\.2\s*s|1200\s*ms/)
    expect(document.body).toHaveTextContent(/no automatic undo|cannot undo.*automatically/i)
    expect(document.body).toHaveTextContent(/approval/i)
    expect(document.body).not.toHaveTextContent(proof)
    expect(screen.queryByRole('button', { name: /approve|execute|run now/i })).toBeNull()

    send.mockResolvedValueOnce(Response.json(receipt, { status: 201 }))
    fireEvent.click(button)
    const next = await screen.findByRole('link', link)
    expect(next).toHaveAttribute('href', '#/changes?tab=pending&queue=37&database=shop-east')
    expect(screen.queryByRole('button', request)).toBeNull()
    expect(send).toHaveBeenCalledTimes(2)
    const [path, init] = send.mock.calls[1]
    expect(path).toBe('/api/v1/migrations/validation')
    expect(init.method).toBe('POST')
    expect(JSON.parse(init.body)).toEqual({ database, sql, proof })
  },
)

it.each([
  { state: 'missing' }, { state: 'validated' }, { state: 'unsupported' },
  { state: 'too_large' }, { state: 'unknown' }, { state: null },
  { proof: undefined }, { proof: proof.slice(1) }, { proof: proof.toUpperCase() },
  { proof: 'z'.repeat(64) }, { proof: [proof] }, { proof: proof + '0' },
  { bytes: -1 }, { bytes: 1.5 }, { bytes: '0' }, { bytes: null }, { bytes: limit + 1 },
  { target: ' ' }, { target: undefined }, { target: {} },
  { column: '' }, { column: 1 }, { column: null },
])('keeps the report read-only for ineligible validation %j', async fields => {
  const { send } = start(withValidation(fields))
  expect(await screen.findByRole('listitem')).toHaveTextContent(row.note)
  noProposal()
  expect(send).toHaveBeenCalledTimes(1)
})

it.each([
  { pg_version: 170009 }, { pg_version: 200000 }, { pg_version: '190000' },
  { pg_version: undefined }, { statements: [row, { ...row, index: 2 }] },
  { statements: [{ ...row, status: 'unrecognized' }] },
  { statements: [{ ...row, index: 2 }] }, { statements: [{ ...row, validation: null }] },
])('keeps ordinary lint results without a unique supported target %#', async fields => {
  const { send } = start({ ...report, ...fields })
  expect(await screen.findByRole('list')).toHaveTextContent(row.hazards[0].description)
  noProposal()
  expect(send).toHaveBeenCalledTimes(1)
})

it.each([{ static: true }, { requested_database: 'copy' }, { statements: [] }])(
  'rejects an unbound review %#', async fields => {
    const { send } = start({ ...report, ...fields })
    expect(await screen.findByRole('alert')).toHaveTextContent(/database/i)
    noProposal()
    expect(send).toHaveBeenCalledTimes(1)
  },
)

it('uses only the proof and SQL from the latest check', async () => {
  const { send } = await ready()
  const next = sql.replace('positive', 'required')
  const revised = { target: target.replace('positive', 'required'), proof: 'd'.repeat(64) }
  edit(next)
  noProposal()
  const result = withValidation(revised)
  result.statements[0].statement = row.statement.replace('positive', 'required')
  send.mockResolvedValueOnce(Response.json(result))
  check()
  send.mockResolvedValueOnce(Response.json(receipt, { status: 201 }))
  fireEvent.click(await screen.findByRole('button', request))
  expect(await screen.findByRole('link', link)).toBeVisible()
  expect(JSON.parse(send.mock.calls[2][1].body)).toEqual({
    database, sql: next, proof: revised.proof,
  })
  choose('copy')
  noProposal()
  choose(database)
  noProposal()
})

it.each([{ rows: [] }, { rows: [...databases, { name: database }] }])(
  'retires the review when the database disappears or becomes ambiguous %#', async ({ rows }) => {
    const { rerender, send } = await ready()
    rerender(page(rows))
    noProposal()
    rerender(page())
    noProposal()
    expect(screen.getByRole('textbox')).toHaveValue(sql)
    expect(send).toHaveBeenCalledTimes(1)
  },
)

it.each(['database', 'sql'])('drops a late receipt after changing %s', async field => {
  const { button, send } = await ready()
  let finish
  send.mockImplementationOnce(() => new Promise(resolve => { finish = resolve }))
  fireEvent.click(button)
  fireEvent.click(button)
  expect(send).toHaveBeenCalledTimes(2)
  if (field === 'database') {
    choose('copy')
    choose(database)
  } else {
    edit('SELECT 1')
    edit(sql)
  }
  noProposal()
  await act(async () => { finish(Response.json(receipt, { status: 201 })) })
  noProposal()
  expect(screen.queryByRole('alert')).toBeNull()
  expect(send).toHaveBeenCalledTimes(2)
})

it.each([
  [409, 'The target changed. Check it again.'],
  [422, 'Policy prevents validation. Review policy in Changes.'],
])('reports refusal %i and retires the old proof', async (status, error) => {
  const { send, button } = await ready()
  send.mockResolvedValueOnce(Response.json({ error }, { status }))
  fireEvent.click(button)
  expect(await screen.findByRole('alert')).toHaveTextContent(error)
  noProposal()
  expect(send).toHaveBeenCalledTimes(2)
  send.mockResolvedValueOnce(Response.json(report))
  check()
  expect(await screen.findByRole('button', request)).toBeEnabled()
  expect(screen.queryByRole('alert')).toBeNull()
})

it.each([
  [200, receipt], [202, receipt], [503, { error: 'Could not queue.' }], [201, null],
  [201, { ...receipt, database: 'copy' }], [201, { ...receipt, error: 'Refused' }],
  [201, { ...receipt, queue_id: 0 }], [201, { ...receipt, queue_id: 1.5 }],
  [201, { ...receipt, queue_id: Number.MAX_SAFE_INTEGER + 1 }], [201, { database }],
])('never claims success after an uncertain response %#', async (status, body) => {
  const { send, button } = await ready()
  send.mockResolvedValueOnce(Response.json(body, { status }))
  fireEvent.click(button)
  expect(await screen.findByRole('alert')).toHaveTextContent(/Changes/i)
  noProposal()
  expect(send).toHaveBeenCalledTimes(2)
})

it.each(['offline', 'invalid JSON'])('leaves an uncertain request alone when %s', async cause => {
  const { send, button } = await ready()
  if (cause === 'offline') send.mockRejectedValueOnce(new TypeError('offline'))
  else send.mockResolvedValueOnce(new Response('{', { status: 201 }))
  fireEvent.click(button)
  expect(await screen.findByRole('alert')).toHaveTextContent(/Changes/i)
  noProposal()
  expect(send).toHaveBeenCalledTimes(2)
})

it('stops waiting for a stalled request without retrying it', async () => {
  const { send, button } = await ready()
  vi.useFakeTimers()
  send.mockImplementationOnce((_, { signal }) => new Promise((resolve, reject) =>
    signal.addEventListener('abort', () => reject(new DOMException('timeout', 'AbortError')))))
  fireEvent.click(button)
  await act(async () => { await vi.advanceTimersByTimeAsync(30000) })
  expect(send.mock.calls[1][1].signal.aborted).toBe(true)
  expect(screen.getByRole('alert')).toHaveTextContent(/Changes/i)
  noProposal()
  expect(send).toHaveBeenCalledTimes(2)
})

const live = { name: database, id: 8, database_id: 8, registration_key: 'a'.repeat(64) }
const other = { name: 'copy', id: 0, database_id: 0, registration_key: 'b'.repeat(64) }
const replacement = { ...live, registration_key: 'c'.repeat(64) }

function selectedMember() {
  const send = vi.fn()
  vi.stubGlobal('fetch', send)
  const editor = rows => <MigrationCheckPage database="copy" databases={rows} />
  const { rerender } = render(editor([live, other]))
  choose(database)
  edit(sql)
  const refresh = (member, peer = other) => rerender(editor([peer, member]))
  return { send, refresh }
}

async function reviewMember() {
  const view = selectedMember()
  view.send.mockResolvedValueOnce(Response.json(report))
  check()
  expect(await screen.findByRole('button', request)).toBeEnabled()
  expect(JSON.parse(view.send.mock.calls[0][1].body)).toEqual({ database, sql })
  return view
}

function retired() {
  noProposal()
  expect(screen.queryByRole('list')).toBeNull()
  expect(screen.getByRole('textbox')).toHaveValue(sql)
  expect(screen.getByRole('combobox')).toHaveValue(database)
}

it.each([
  replacement, { ...live, id: 9, database_id: 9 }, { ...live, registration_key: undefined },
])('discards a proof when the selected alias changes registration %#', async next => {
  const { send, refresh } = await reviewMember()
  refresh(next)
  retired()
  refresh(live)
  retired()
  expect(send).toHaveBeenCalledTimes(1)
})

it('keeps the receipt through unrelated updates but removes it on alias reuse', async () => {
  const { send, refresh } = await reviewMember()
  refresh({ ...live }, { ...other, registration_key: 'd'.repeat(64) })
  send.mockResolvedValueOnce(Response.json(receipt, { status: 201 }))
  fireEvent.click(screen.getByRole('button', request))
  const prior = await screen.findByRole('link', link)
  refresh({ ...live, status: 'connected' })
  expect(prior).toHaveAttribute('href', '#/changes?tab=pending&queue=37&database=shop-east')
  expect(prior).toBeVisible()
  refresh(replacement)
  retired()
  expect(send).toHaveBeenCalledTimes(2)
})

it.each(['review', 'request'])('ignores a late %s after registration replacement', async phase => {
  const submitting = phase === 'request'
  const { send, refresh } = submitting ? await reviewMember() : selectedMember()
  let finish
  send.mockImplementationOnce(() => new Promise(resolve => { finish = resolve }))
  if (submitting) fireEvent.click(screen.getByRole('button', request))
  else check()
  const { signal } = send.mock.calls.at(-1)[1]
  refresh({ ...live }, { ...other, registration_key: 'd'.repeat(64) })
  expect(signal.aborted).toBe(false)
  refresh(replacement)
  expect(signal.aborted).toBe(true)
  retired()
  const next = 'f'.repeat(64)
  send.mockResolvedValueOnce(Response.json(withValidation({ proof: next })))
  check()
  const button = await screen.findByRole('button', request)
  await act(async () => {
    finish(submitting ? Response.json(receipt, { status: 201 }) : Response.json(report))
  })
  expect(screen.queryByRole('link', link)).toBeNull()
  send.mockResolvedValueOnce(Response.json({ database, queue_id: 52 }, { status: 201 }))
  fireEvent.click(button)
  expect(await screen.findByRole('link', link)).toHaveAttribute('href',
    '#/changes?tab=pending&queue=52&database=shop-east')
  expect(JSON.parse(send.mock.calls.at(-1)[1].body)).toEqual({ database, sql, proof: next })
})

const unmeasured = { ...row.hazards[0], size_known: false, size: 'unknown' }

it('keeps the physical heap size when validation has no row estimate', async () => {
  const statement = { ...row, hazards: [unmeasured] }
  await ready({ ...report, statements: [statement] })
  const details = screen.getByRole('listitem')
  expect(details).toHaveTextContent(validation.bytes.toLocaleString() + ' bytes')
  expect(details).toHaveTextContent(unmeasured.description)
  expect(details).not.toHaveTextContent(/table size could not be checked/i)
})

it('keeps the size warning when no separate measurement was confirmed', async () => {
  const statement = { ...row, validation: undefined, hazards: [unmeasured] }
  start({ ...report, statements: [statement] })
  expect(await screen.findByRole('listitem')).toHaveTextContent(/table size could not be checked/i)
  noProposal()
})

it.each([
  [202, report], [200, { ...report, error: 'The catalog read failed.' }],
])('rejects an incomplete or contradictory lint response %#', async (status, body) => {
  const { send } = selectedMember()
  send.mockResolvedValueOnce(Response.json(body, { status }))
  check()
  expect(await screen.findByRole('alert')).toHaveTextContent(/check|review|database/i)
  noProposal()
  expect(send).toHaveBeenCalledTimes(1)
})

it.each([
  'SELECT 1', target + '; SELECT 1', row.statement, 'ALTER TABLE "sales" VALIDATE CONSTRAINT "x"',
  target.replace('ledger', 'l'.repeat(64)), target.replace('ledger', 'a.b'),
])('never offers an unrelated or noncanonical operation %#', async value => {
  const { send } = start(withValidation({ target: value }))
  expect(await screen.findByRole('listitem')).toHaveTextContent(row.note)
  noProposal()
  expect(send).toHaveBeenCalledTimes(1)
})

it('preserves case and the maximum identifier length in a canonical target', async () => {
  const operation = 'ALTER TABLE "V1"."Ledger" VALIDATE CONSTRAINT "_' + 'A'.repeat(62) + '"'
  const { send } = selectedMember()
  const result = withValidation({ target: operation, column: 'Order_ID' })
  result.statements[0].statement = operation
  send.mockResolvedValueOnce(Response.json(result))
  edit(operation)
  check()
  expect(await screen.findByRole('button', request)).toBeEnabled()
  expect(screen.getByRole('listitem')).toHaveTextContent('"Order_ID"')
  expect(JSON.parse(send.mock.calls[0][1].body)).toEqual({ database, sql: operation })
})

it.each([
  { status: 'rejected' }, { status: 'executed' }, { executed: true }, { execution_started: true },
  { ok: false }, { unexpected: true },
])('withholds the link after an invalid or contradictory queue receipt %#', async fields => {
  const { send, button } = await ready()
  send.mockResolvedValueOnce(Response.json({ ...receipt, ...fields }, { status: 201 }))
  fireEvent.click(button)
  expect(await screen.findByRole('alert')).toHaveTextContent(/Changes/i)
  noProposal()
  expect(send).toHaveBeenCalledTimes(2)
})

const otherTable = target.replace('ledger', 'book')
const otherConstraint = target.replace('positive', 'required')
const unrelated = { rule_id: 'ddl_drop_column', description: 'A column would be lost.' }

it.each([
  { validation: { ...validation, target: otherTable } },
  { validation: { ...validation, target: otherConstraint } },
  { validation: { ...validation, target: target.replace('sales', 'Sales') } },
  { validation: { ...validation, target: target.replace('positive', 'Positive') } },
  { statement: otherTable },
  { statement: undefined }, { statement: '' },
  { statement: otherTable, validation: { ...validation, target: otherTable } },
  { hazards: [unrelated] }, { hazards: [...row.hazards, unrelated] },
  { hazards: [] }, { hazards: null }, { hazards: [null] },
  { hazards: [{ ...row.hazards[0], table: 'sales.book' }] },
])('keeps mixed statement and validation evidence read-only %#', async fields => {
  const { send } = start({ ...report, statements: [{ ...row, ...fields }] })
  expect(await screen.findByRole('listitem')).toHaveTextContent(row.note)
  noProposal()
  expect(send).toHaveBeenCalledTimes(1)
})

const mixed = 'alter TABLE SALES . "Ledger" validate constraint "Required"'
const quoted = 'ALTER TABLE "sales"."Ledger" VALIDATE CONSTRAINT "Required"'

it.each([
  quoted.replace('Ledger', 'ledger'), quoted.replace('Required', 'required'),
  quoted.replace('"sales"', '"SALES"'),
])('rejects a case-only change to the canonical display %#', async wrong => {
  const { send } = selectedMember()
  const result = withValidation({ target: wrong })
  result.statements[0].statement = mixed
  send.mockResolvedValueOnce(Response.json(result))
  edit(mixed)
  check()
  expect(await screen.findByRole('listitem')).toHaveTextContent(row.note)
  noProposal()
  expect(send).toHaveBeenCalledTimes(1)
})

it('preserves quoted names and the original request through display comparison', async () => {
  const { send } = selectedMember()
  const result = withValidation({ target: quoted })
  const source = mixed.replace(' TABLE', '\n TABLE') + ' ;\n'
  result.statements[0].statement = mixed
  result.statements[0].hazards = [{ ...row.hazards[0], table: 'sales.Ledger' }]
  send.mockResolvedValueOnce(Response.json(result))
  edit(source)
  check()
  const button = await screen.findByRole('button', request)
  expect(screen.getByRole('listitem')).toHaveTextContent(quoted)
  send.mockResolvedValueOnce(Response.json(receipt, { status: 201 }))
  fireEvent.click(button)
  expect(await screen.findByRole('link', link)).toBeVisible()
  expect(JSON.parse(send.mock.calls[1][1].body)).toEqual({ database, sql: source, proof })
})
