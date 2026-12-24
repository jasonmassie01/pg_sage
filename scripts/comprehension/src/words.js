// words.js: the words of each card, filled from CATALOGUE, and the reason for each decision.
// sidecar/web/scripts/comprehension.mjs puts CATALOGUE here from the catalogue of the product, so both always agree.
const fill = (text, values) => (text || '').replace(/\{(\w+)\}/g,
  (all, name) => (name in values ? values[name] : all));

const minutesSince = (d, end = now()) => {
  const n = Math.max(1, Math.round((end - d) / 60000));
  return `${n} ${n === 1 ? 'minute' : 'minutes'}`;
};

// cardWords: title, effect, doing, todo, sure, undo, checking, known, names, urgency, horizon,
// who, buttons, cardId, sql.
function cardWords(id, name) {
  const card = CATALOGUE[name || ISSUES[id].copy];
  const values = { database: 'shop', schema: 'public', duration: minutesSince(STUCK_SINCE),
    ...ISSUES[id].values };
  const out = { urgency: card.urgency, horizon: card.horizon || '', who: card.who,
    buttons: card.buttons.map((b) => (b.confirm ? { ...b, confirm: {
      title: fill(b.confirm.title, values), lines: b.confirm.lines.map((t) => fill(t, values)),
      yes: fill(b.confirm.yes, values), no: fill(b.confirm.no, values) } } : b)),
    cardId: fill(card.id, values), object: fill(card.object, values) };
  ['title', 'effect', 'doing', 'todo', 'sure', 'undo', 'checking', 'known',
    'names'].forEach((k) => {
    out[k] = fill(card[k], values);
  });
  const sql = ((card.details || {}).sql || []).map((s) => fill(s, values)).join('\n');
  return sql ? { ...out, sql } : out;
}

// issueOf: the issue as it is now. Some words depend on your answers or on the time.
function issueOf(id) {
  const name = id === 'shop-backup' && BACKUP_COPY[S.backup];
  const issue = { ...ISSUES[id], ...cardWords(id, name) };
  if (name) Object.assign(issue, BACKUP_STEPS[S.backup]);
  if (id === 'orders-stuck' && endsAlone()) {
    issue.doing = `pg_sage ends it at ${clock(stuckDue())} if it still blocks others.`;
  }
  return issue;
}

const REASONS = {
  allowed: ['You allowed this kind of change, so pg_sage does it and tells you.',
    'You don\'t need to do anything.'],
  ask_first: ['You asked pg_sage to check with you before each change.', ''],
  always_ask: ['pg_sage always asks before this kind of change.', ''],
  learning_week: ['pg_sage is still learning this database: day {day} of 7.', ''],
  stepped_back: ['Two changes like this were undone in 30 days, so pg_sage asks again.', ''],
  stuck_work_off: ['You have not allowed pg_sage to end stuck sessions by itself.', ''],
  stuck_too_early: ['It has not been stuck for {minutes} minutes yet.', ''],
  no_undo: ['pg_sage cannot undo this change or check that it helped, so it asks first.', ''],
  decided_before: ['You decided about this change before, so pg_sage asks you again.', ''],
  watch_only: ['pg_sage only watches this database, so it changed nothing.',
    'Choose Ask me first if you want pg_sage to offer fixes.'],
  missing_privilege: ['pg_sage is not allowed to make this change yet.',
    'Give pg_sage access first.'],
  emergency_stop: ['All changes are stopped on this database, so nothing runs.',
    'Press Resume changes when you are ready.'],
  away: ['pg_sage cannot reach shop.', 'Get shop back first.'],
};
function reasonOf(code) {
  const values = { day: S.day, minutes: S.stuckMinutes };
  return REASONS[code].map((t) => fill(t, values));
}
