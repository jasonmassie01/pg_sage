// data.js: the example database "shop". Row counts, sizes and times were measured on the
// review's test copy (Postgres 17, 2026-12-22). Sessions, dates and free space are examples.
const TABLES = ['customers', 'orders', 'order_items', 'events', 'tickets'];

const ACCESS_SQL = [
  '-- Run once as postgres, connected to shop. Afterwards sage_agent can also read and change '
    + 'the rows of these tables.',
  '-- It locks each table for a moment. If one is busy, nothing changes: run it again.',
  'BEGIN;',
  "SET LOCAL lock_timeout = '2s';",
  'CREATE ROLE shop_owner NOLOGIN;',
  '-- So that postgres keeps its rights:',
  'GRANT shop_owner TO CURRENT_USER WITH INHERIT TRUE;',
  'GRANT USAGE, CREATE ON SCHEMA public TO shop_owner;',
  ...TABLES.map((t) => `ALTER TABLE public.${t} OWNER TO shop_owner;`),
  'GRANT shop_owner TO sage_agent WITH INHERIT TRUE;',
  '-- Lets pg_sage end a stuck session:',
  'DO $$ BEGIN GRANT pg_signal_backend TO sage_agent WITH INHERIT TRUE;',
  'EXCEPTION WHEN insufficient_privilege THEN',
  "  RAISE NOTICE 'An administrator must give pg_signal_backend.'; END $$;",
  'COMMIT;',
].join('\n');

const ACCESS_BACK_SQL = [
  'REVOKE shop_owner FROM sage_agent;',
  'REVOKE pg_signal_backend FROM sage_agent;',
].join('\n');

const DUMP_CMD = 'pg_dump -Fc -h db.shop.example -U backup_user -d shop -f shop.dump';

const RESTORE_STEPS = [
  'Make an empty database next to shop, for example shop_restore_test. It needs about 124 MB.',
  'Restore the newest backup into it.',
  'Compare the number of rows in orders with shop.',
  'Come back and press I tested it.',
];

const TICKET_SQL = [
  'ALTER SEQUENCE public.tickets_id_seq AS bigint;',
  'ALTER TABLE public.tickets ALTER COLUMN id TYPE bigint;',
].join('\n');

const AGENT_TEXT = [
  'Database: shop (Postgres 17). Table: public.tickets, about 1,000 rows.',
  'Problem: tickets.id is a 32-bit integer and its counter is at 1,900,000,000',
  'of 2,147,483,647. After the last number, inserts fail.',
  'Task: move tickets.id to bigint.',
  '1. Find every place in the app that stores a ticket ID in a 32-bit type. Fix it first.',
  '2. Add a migration with:',
  TICKET_SQL,
  '3. The second command locks the table while it runs. Set lock_timeout to 2s.',
  '4. Do not run this on shop. Open a pull request.',
].join('\n');

// One record per problem. The words of its card come from the catalogue (`copy`, `values`).
// `kind` is the kind of change; without it a person has to act.
const BUILD_BLOCKS = 'No. Your app can read and write.';
const ISSUES = {
  'orders-stuck': {
    copy: 'lock_pileup', kind: 'stuck_work', area: 'Speed', table: 'orders',
    values: { table: 'orders', waiters: '4 sessions', app: 'nightly-report',
      freed: '4 waiting sessions', pid: '20048', state: 'idle in transaction' },
    ignore: 'More sessions may wait behind it. If they use up all connections, '
      + 'the whole app stops answering.',
    plan: 'End the one session that holds orders. What it had not saved is lost. '
      + 'The others can then go on.',
    time: 'About 1 second (estimate)', blocks: 'No. It frees the sessions that wait.',
    waiting: 'End a session of nightly-report', working: 'Ending a session of nightly-report',
    done: 'Ended a session of nightly-report',
    banner: 'Ending the session that holds up orders',
    result: 'helped', resultText: 'All 4 sessions went on.', undoSql: '',
    evidence: ['Holder: process 20048, user shop_app, program nightly-report, idle in '
      + 'transaction since 14:02:11, holds a row lock on public.orders.',
    'Waiting behind it, or behind each other (pg_blocking_pids): 20051, 20054, 20060, 20063.',
    'Not checked: what the program nightly-report was doing outside the database.'],
  },
  'shop-unreachable': {
    copy: 'database_unreachable', kind: '', area: 'Safety', table: '', values: {},
    ignore: 'If the server is down, your app cannot read or save anything.',
    steps: ['Open your app. If it works, only pg_sage has lost its way in.',
      'If it does not work, look at the server or at the status page of your host.',
      'If the server runs, check whether the address or the password of pg_sage has changed.'],
    sql: '', undoSql: '',
    evidence: ['connect db.shop.example:5432: connection refused, 14:02:40 to now.',
      'Not checked: everything inside the database since 14:02.'],
  },
  'shop-backup': {
    copy: 'no_known_backup', kind: '', area: 'Backups', table: '', values: {},
    ignore: 'Nothing changes today. If data is deleted by mistake, you may have no way back.',
    sql: 'SHOW archive_mode;', undoSql: '',
    evidence: ['archive_mode = off. A host or a separate tool may still make backups.'],
  },
  'restore-test': {
    copy: 'restore_not_tested', kind: '', area: 'Backups', table: '', values: {},
    ignore: 'Nothing changes today. You would find out about a broken backup on the day that '
      + 'you need it.',
    steps: RESTORE_STEPS, sql: 'SELECT count(*) FROM public.orders;', undoSql: '',
    evidence: ['Backup owner: given by you in Setup.', 'Last test restore: none recorded.',
      'archive_mode = off on this server.'],
  },
  'orders-cleanup': {
    copy: 'cleanup_switched_off', kind: 'table_settings', area: 'Speed', table: 'orders',
    noUndo: true, values: { table: 'orders' },
    ignore: 'Nothing breaks today. orders grows with every change, and reading it takes longer.',
    plan: 'Change one setting on orders, so that Postgres cleans the table by itself again. '
      + 'Somebody turned it off by hand, perhaps for a big load.',
    time: 'Under 1 second (estimate)', blocks: BUILD_BLOCKS,
    waiting: 'Change the cleanup settings of orders',
    working: 'Changing the cleanup settings of orders',
    done: 'Changed the cleanup settings of orders', result: 'not_measurable',
    resultText: 'Cleanup is on. Its first run comes when more rows are deleted.', undoSql: '',
    evidence: ['reloptions of public.orders: autovacuum_enabled=false.',
      '4,480 dead tuples, 0.78% of the table (pgstattuple).',
      'Autovacuum starts at about 78,700 dead tuples (50 + 20% of 393,261 rows).'],
  },
  'ticket-ids': {
    copy: 'id_counter', kind: 'schema', area: 'Space', table: 'tickets',
    values: { table: 'tickets', column: 'id', used: '88' },
    ignore: 'Nothing breaks today. On the day that the numbers run out, every new row in tickets '
      + 'fails.',
    steps: ['A developer checks that the app can store larger ID numbers.',
      'Small table: run the commands under Details. Big table: they lock it for long, so add a '
        + 'new column and fill it step by step.',
      'pg_sage sees the change by itself and closes this issue.'],
    sql: TICKET_SQL, undoSql: '', undoFact: 'pg_sage cannot undo this.',
    evidence: ['public.tickets_id_seq: last_value 1,900,000,000 of 2,147,483,647 (88.5%).',
      'Narrowest column that stores it: public.tickets.id (integer).',
      'Not checked: app code and other systems that store ticket IDs.'],
  },
  'orders-delete': {
    copy: 'unindexed_foreign_key', checkCopy: 'change_checking.foreign_key',
    kind: 'index_add', area: 'Speed', table: 'order_items',
    values: { table: 'order_items', parent: 'orders', rows: '500,000 rows', size: '9 MB',
      column: 'order_id', index: 'order_items_order_id_fk_idx', before: '12 ms' },
    ignore: 'Nothing breaks. Deleting from orders gets slower as order_items grows. '
      + 'It is safe to leave this for now.',
    plan: 'Add one index on order_items. Postgres can then find the matching rows '
      + 'without reading the whole table. It needs about 9 MB.',
    time: 'About 1 second (estimate)', blocks: BUILD_BLOCKS,
    waiting: 'Add an index to order_items', working: 'Adding an index to order_items',
    done: 'Added an index to order_items',
    result: 'helped', resultText: 'Deleting an order: about 12 ms before, under 1 ms now.',
    undoSql: 'DROP INDEX CONCURRENTLY public.order_items_order_id_fk_idx;',
    evidence: ['Foreign key order_items_order_id_fkey has no index on order_id.',
      'Check per delete: 11.9 ms on average over 20 deletes, 500,000 rows read each time.',
      'Free space: 38 GB. The index needs about 9 MB.',
      'Not checked: how often the app deletes orders.'],
  },
  'orders-twin': {
    copy: 'duplicate_index', checkCopy: 'change_checking.removal',
    kind: 'index_remove', area: 'Speed', table: 'orders',
    values: { table: 'orders', size: '3.5 MB', index: 'idx_orders_status_b',
      keep: 'idx_orders_status_a' },
    ignore: 'Nothing breaks. It is safe to leave this for now.',
    plan: 'Check once more that the other copy is there and works. Then remove the spare one.',
    time: 'Under 1 second (estimate)', blocks: BUILD_BLOCKS,
    waiting: 'Remove an index from orders', working: 'Removing an index from orders',
    done: 'Removed an index from orders',
    result: 'helped', resultText: '3.5 MB is free again. The other copy is still in use.',
    undoSql: 'CREATE INDEX CONCURRENTLY idx_orders_status_b\n  ON public.orders (status);',
    evidence: ['Keeps public.idx_orders_status_a. Removes public.idx_orders_status_b.',
      'Same table, column, operator class, collation and predicate.',
      'No constraint uses either index.', 'Not checked: use on read replicas. shop has none.'],
  },
  'customer-email': {
    copy: 'slow_query_needs_index', checkCopy: 'change_checking',
    kind: 'index_add', area: 'Speed', table: 'customers',
    values: { table: 'customers', column: 'email', index: 'customers_email_idx',
      duration: '0.7 ms', calls: '9,000 times', saved: '6 seconds' },
    ignore: 'Nothing breaks. The search gets slower as customers grows.',
    plan: 'Add one index on customers, so that the search reads far fewer rows. '
      + 'If no search uses it in 3 days, pg_sage removes it again.',
    time: 'About 1 second (estimate)', blocks: BUILD_BLOCKS,
    waiting: 'Add an index to customers', working: 'Adding an index to customers',
    done: 'Added an index to customers',
    result: 'helped', resultText: 'A search by email: 0.7 ms before, under 0.1 ms now.',
    undoSql: 'DROP INDEX CONCURRENTLY public.customers_email_idx;',
    evidence: ['Measured before and after: 0.72 ms and 0.015 ms. Index size 808 kB.'],
  },
  'orders-stats': {
    copy: 'missing_statistics', kind: 'upkeep', area: 'Speed', table: 'orders',
    values: { table: 'orders', rows: '390,000 rows', last: 'never' }, nothingToUndo: true,
    ignore: 'Nothing breaks. Pages that use orders may stay slower than they have to be.',
    plan: 'Let Postgres read a sample of orders and update what it knows about it.',
    time: 'Under 1 minute (estimate)', blocks: BUILD_BLOCKS,
    waiting: 'Refresh what Postgres knows about orders',
    working: 'Refreshing what Postgres knows about orders',
    done: 'Refreshed what Postgres knows about orders',
    result: 'not_measurable', resultText: 'No query was slow because of this.', undoSql: '',
    evidence: ['public.orders had no statistics after it was loaded.'],
  },
};

const RISKS = {
  upkeep: 'This changes no data and does not block your app.',
  index_add: 'It can take long while old work is open, and cleanup of this table waits meanwhile. '
    + 'If it fails, pg_sage removes what is left.',
  index_remove: 'A search that used this index can get slower until you undo this.',
  table_settings: 'This changes a setting of this table, not the data in it.',
  stuck_work: 'What that session has not saved yet is lost.',
  schema: 'This can make your app wait, and old app code may stop working.',
};

const BACKUP_COPY = { none: 'backup_nobody', unsure: 'backup_unsure' };
const BACKUP_STEPS = {
  none: { command: DUMP_CMD, steps: ['On another machine, run the command below.',
    'Check that the file is there and is not empty.',
    'Run it every night, then answer the question again.'] },
  unsure: { steps: ['Look in the control panel of your host for “backups” or “snapshots”.',
    'Ask whoever set up the server.', 'Then answer the question below again.'] },
};

const KINDS = [
  ['upkeep', 'Clean up tables and refresh their numbers'],
  ['index_add', 'Add an index'],
  ['table_settings', 'Change the cleanup settings of a table'],
  ['index_remove', 'Remove an index'],
  ['server_settings', 'Change server settings'],
  ['schema', 'Change tables and columns'],
  ['security', 'Change who can do what'],
  ['stuck_work', 'End a session that holds up others'],
];

const ALWAYS_ASK = [
  'Delete data, or anything that cannot be rebuilt exactly',
  'Remove an index',
  'Change table columns or their types',
  'Restart, switch or upgrade the server',
  'Change permissions or security',
  'Anything that costs money',
  'Anything expected to block writes for more than 1 second',
  'Anything that pg_sage cannot undo or check',
];

const PERMISSIONS = {
  watch: ['Watch only', 'pg_sage looks and tells you. It changes nothing.'],
  ask: ['Ask me first', 'pg_sage prepares each change and waits for your yes.'],
  act: ['Do safe things and tell me',
    'pg_sage does routine work alone, tells you, and asks about the rest.'],
};

const BACKUP_BY = {
  host: ['My host does it', 'For example RDS, Cloud SQL, Supabase or Neon.'],
  own: ['My own script or tool does it', 'For example pg_dump every night.'],
  none: ['Nobody does it', 'pg_sage shows you how to start.'],
  unsure: ['I am not sure', 'pg_sage shows you how to find out.'],
};

const ADVANCED = [
  ['checkup', 'Check-up'], ['workload', 'Workload'], ['database', 'Database details'],
  ['history', 'Full record'], ['messages', 'Message log and rules'],
  ['agents', 'Agents'], ['people', 'People'], ['facts', 'Facts'], ['runbooks', 'Runbooks'],
  ['slos', 'SLOs'], ['all-settings', 'All settings'], ['breakroom', 'Breakroom'],
];
const ACCOUNT = [['account', 'Your account'], ['sign-out', 'Sign out']];
