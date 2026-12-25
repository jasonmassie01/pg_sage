// store.js: the one state in memory, the permission decision and the life of a change.
// The real product does all of this on the server. Pages only read and render it.
let S = null;
const DAY = 86400000;
const START = new Date(2026, 11, 22, 14, 6);
const WORK_MS = 2500;
const STUCK_SINCE = new Date(2026, 11, 22, 14, 2);

const OPEN_ISSUES = ['orders-cleanup', 'ticket-ids', 'orders-delete', 'orders-twin'];
const EARLIER = [['orders-stats', 1, 'you', 'not_measurable'],
  ['customer-email', 2, 'you', 'helped']];

// `day` is the day of the learning week. Day 4 is 22 December, so day 12 is eight days later.
const SCENARIOS = {
  'first-hour': {
    name: 'First hour', day: 1, issues: ['shop-backup', 'ticket-ids', 'orders-delete'],
    access: false, backup: null, tested: '', reach: null, permissionSaved: false,
    notChecked: ['Speed needs a day of activity'],
  },
  plan: { name: 'Things to plan', day: 4, issues: OPEN_ISSUES, changes: EARLIER },
  clear: {
    name: 'All clear', day: 12, skipped: 8, issues: [], level: 'act',
    changes: [['orders-stats', 0, 'pg_sage', 'not_measurable'],
      ['orders-delete', 6, 'you', 'helped'], ['orders-twin', 7, 'you', 'helped'],
      ['orders-cleanup', 7, 'you', 'not_measurable']],
    closed: { 'ticket-ids': 'Solved by a developer on 24 Dec' },
  },
  outage: { name: 'Outage', day: 4, issues: ['orders-stuck', ...OPEN_ISSUES], changes: EARLIER },
  unreachable: {
    name: 'Can\'t tell', day: 4, issues: ['shop-unreachable', ...OPEN_ISSUES], reachable: false,
    notChecked: ['shop has not answered since 14:02'], changes: EARLIER,
  },
};

function change([issue, daysAgo, by, resultState]) {
  const at = new Date(START.getTime() + (S.skipped - daysAgo) * DAY - 3 * 3600000);
  return { issue, at, by, runState: 'done', resultState, undoing: false };
}

const MAIL = { host: 'gmail', region: '', server: '', port: '587', user: '', pass: '' };

function load(key) {
  if (S) S.timers.forEach(clearTimeout);
  const base = { access: true, backup: 'host', tested: '3\u00a0Dec', reach: 'chat',
    ...SCENARIOS[key] };
  S = {
    key, day: base.day, skipped: base.skipped || 0, loadedAt: Date.now(), timers: [], tries: 0,
    issues: [...base.issues], changes: [], closed: { ...(base.closed || {}) }, later: {}, never: {},
    asked: {}, events: [], reachable: base.reachable !== false, notChecked: base.notChecked || [],
    access: base.access, level: base.level || 'ask',
    permissionSaved: base.permissionSaved !== false, stuckOn: false, stuckMinutes: 5,
    backup: base.backup, tested: base.tested, reach: base.reach,
    chatUrl: base.reach ? 'https://hooks.slack.com/services/example' : '',
    email: '', mail: { ...MAIL }, publicUrl: 'https://sage.shop.example',
    stopped: false, stoppedAt: null, offerDeclined: false, chat: [], form: {},
    settings: { when: 'any', weekly: 'Monday', restore: '3 months', limit: 'normal',
      zone: 'Local time' },
  };
  S.changes = (base.changes || []).map(change);
}

function now() {
  return new Date(START.getTime() + S.skipped * DAY + (Date.now() - S.loadedAt));
}
const two = (n) => String(n).padStart(2, '0');
// clock: your own time zone. With the setting UTC, the time says so.
const clock = (d) => (S.settings.zone === 'UTC'
  ? `${two(d.getUTCHours())}:${two(d.getUTCMinutes())} UTC`
  : `${two(d.getHours())}:${two(d.getMinutes())}`);
const since = () => clock(STUCK_SINCE);
function dayName(d) {
  return d.toLocaleDateString('en-GB', { day: 'numeric', month: 'short' }).replace(' ', '\u00a0');
}
function when(d) {
  const today = dayName(d) === dayName(now());
  return today ? `Today ${clock(d)}` : `${dayName(d)} ${clock(d)}`;
}
const plusDays = (n) => new Date(now().getTime() + n * DAY);
const learned = () => S.day > 7;
const learningEnds = () => dayName(plusDays(8 - S.day));

// decide: the one answer to "may this change run?". Every answer has a reason from REASONS.
function decide(kind, level = S.level, stuckOn = S.stuckOn) {
  if (S.stopped) return ['refuse', 'emergency_stop'];
  if (!S.reachable) return ['refuse', 'away'];
  if (level === 'watch') return ['tell', 'watch_only'];
  if (!S.access) return ['tell', 'missing_privilege'];
  return level === 'ask' ? ['ask', 'ask_first'] : decideAct(kind, stuckOn);
}

function decideAct(kind, stuckOn) {
  if (kind === 'upkeep') return ['run', 'allowed'];
  if (steppedBack(kind)) return ['ask', 'stepped_back'];
  if (kind === 'index_add' || kind === 'table_settings') {
    return learned() ? ['run', 'allowed'] : ['ask', 'learning_week'];
  }
  if (kind === 'stuck_work') return stuckOn ? ['run', 'allowed'] : ['ask', 'stuck_work_off'];
  return ['ask', 'always_ask'];
}

// steppedBack: two undone changes of one kind in 30 days, and pg_sage asks again.
function steppedBack(kind) {
  return S.changes.filter((c) => ISSUES[c.issue].kind === kind && c.resultState === 'undone'
    && now() - c.undoneAt < 30 * DAY).length > 1;
}

const stuckDue = () => new Date(STUCK_SINCE.getTime() + S.stuckMinutes * 60000);
// endsAlone: pg_sage will end the session at stuckDue, unless you end it or press Cancel first.
const endsAlone = () => S.stuckOn && S.reachable && !S.stopped && !S.asked['orders-stuck']
  && now() < stuckDue();

// decideIssue: facts about this one change can only make the answer more careful.
function decideIssue(id) {
  const [verdict, code] = decide(ISSUES[id].kind);
  if (verdict !== 'run') return [verdict, code];
  if (ISSUES[id].noUndo) return ['ask', 'no_undo'];
  if (S.asked[id]) return ['ask', 'decided_before'];
  if (id === 'orders-stuck' && now() < stuckDue()) return ['ask', 'stuck_too_early'];
  return [verdict, code];
}

const LABELS = {
  checking: 'Done, checking that it helps', helped: 'Done, it helped',
  no_clear_effect: 'Done, no clear effect', not_measurable: 'Done, cannot be measured',
  undone: 'Undone',
};
function label(c) {
  if (c.undoing || c.runState === 'running') return 'Working';
  if (c.runState === 'scheduled') return 'Scheduled for 02:00';
  if (c.runState === 'cancelled') return `Did not run (${c.why})`;
  return LABELS[c.resultState];
}

// changeText: "Added" only when it was added.
const TENSE = { done: 'done', running: 'working' };
const changeText = (c) => ISSUES[c.issue][TENSE[c.runState] || 'waiting'];
const latest = (issue) => S.changes.find((c) => c.issue === issue);
const isLive = (c) => c.undoing || ['running', 'scheduled'].includes(c.runState);
const canUndo = (c) => c.runState === 'done' && !c.undoing && c.resultState !== 'undone'
  && Boolean(ISSUES[c.issue].undoSql) && S.reachable;

// statusOf: one status per issue. Home, Issues, Changes and Ask all use this text.
function statusOf(id) {
  const c = latest(id);
  if (c && isLive(c)) return { key: 'working', text: label(c) };
  if (S.never[id]) return { key: 'never', text: `Never for ${ISSUES[id].table}` };
  if (S.later[id] && !isNow(id)) {
    return { key: 'later', text: `Not now, until ${dayName(S.later[id])}` };
  }
  if (c && c.resultState === 'checking') return { key: 'checking', text: label(c) };
  if (S.closed[id]) return { key: 'fixed', text: S.closed[id] };
  if (!S.issues.includes(id)) return { key: 'fixed', text: c ? label(c) : 'Solved',
      tone: c && c.resultState };
  return openStatus(id, ISSUES[id]);
}

// "Not now" on an Act now card is one hour of quiet. The card stays, and Home still says Act now.
const isNow = (id) => cardOfCopy(id).urgency === 'now';
const cardOfCopy = (id) => CATALOGUE[ISSUES[id].copy];
const hasFix = (id) => Boolean(ISSUES[id].kind) && cardOfCopy(id).who !== 'developer';

function openStatus(id, issue) {
  if (S.later[id]) return { key: 'open', text: `Not now, until ${clock(S.later[id])}` };
  if (cardOfCopy(id).who === 'developer') return { key: 'open', text: 'Needs a developer' };
  if (!issue.kind) return { key: 'open', text: 'Needs you' };
  const [verdict] = decideIssue(id);
  if (verdict === 'ask') return { key: 'waiting', text: 'Waiting for you' };
  if (verdict === 'run') return { key: 'open', text: 'Starts soon' };
  if (verdict === 'refuse') return { key: 'open', text: 'On hold' };
  return { key: 'open', text: S.level === 'watch' ? 'Only watching' : 'Needs access' };
}

function idsWith(...keys) {
  const all = [...new Set([...S.issues, ...S.changes.map((c) => c.issue),
    ...Object.keys(S.closed)])];
  return all.filter((id) => keys.includes(statusOf(id).key));
}
const waitingIds = () => idsWith('waiting');
const openIds = () => idsWith('open', 'waiting');

function later(ms, fn) {
  S.timers.push(setTimeout(fn, ms));
}

function start(id, by) {
  const scheduled = S.settings.when === 'night' && !isNow(id);
  const c = { issue: id, at: now(), by, runState: scheduled ? 'scheduled' : 'running',
    resultState: 'none', undoing: false };
  S.changes.unshift(c);
  if (scheduled) say(`Scheduled for 02:00: ${ISSUES[id].waiting}.`);
  else work(c);
}

function work(c) {
  c.runState = 'running';
  say(`Working: ${ISSUES[c.issue].working}.`);
  later(WORK_MS, () => finish(c));
}

function finish(c) {
  if (c.runState !== 'running') return;
  c.runState = 'done';
  c.resultState = c.issue === 'orders-stuck' ? 'helped' : 'checking';
  S.issues = S.issues.filter((id) => id !== c.issue);
  say(`${label(c)}: ${ISSUES[c.issue].done}.`);
  render();
}

function undo(c) {
  c.undoing = true;
  S.asked[c.issue] = true;
  say(`Working: undoing “${ISSUES[c.issue].done}”.`);
  later(WORK_MS, () => {
    if (!c.undoing) return;
    c.undoing = false;
    c.resultState = 'undone';
    c.undoneAt = now();
    if (!S.issues.includes(c.issue)) S.issues.push(c.issue);
    S.later[c.issue] = plusDays(7);
    say(`Undone: ${ISSUES[c.issue].done}.`);
    render();
  });
}

// cancelChanges stops changes with a reason. An undo that runs goes on: it puts things back.
function cancelChanges(states, why) {
  const hit = S.changes.filter((c) => states.includes(c.runState));
  hit.forEach((c) => Object.assign(c, { runState: 'cancelled', why }));
  return hit.length;
}

// runAllowed: with "Do safe things and tell me", allowed work starts without a question.
function runAllowed() {
  S.issues.filter((id) => hasFix(id)
    && ['open', 'waiting'].includes(statusOf(id).key) && decideIssue(id)[0] === 'run')
    .forEach((id) => start(id, 'pg_sage'));
}

// watchStuck: comes back when the time that you allowed for stuck work is over.
function watchStuck() {
  if (!S.stuckOn || !S.issues.includes('orders-stuck') || now() >= stuckDue()) return;
  later(stuckDue() - now(), () => { runAllowed(); render(); });
}

// A result can come after one day. The removal of an index is watched for 7 days.
const CHECK_DAYS = { index_remove: 7 };
const isOver = (c) => now() - c.at >= (CHECK_DAYS[ISSUES[c.issue].kind] || 1) * DAY;

function skipDay() {
  S.skipped += 1;
  S.day += 1;
  S.notChecked = S.reachable ? [] : S.notChecked;
  S.changes.forEach((c) => {
    if (c.runState === 'scheduled') work(c);
    else if (c.resultState === 'checking' && !c.undoing && isOver(c)) settle(c);
  });
  Object.keys(S.later).filter((id) => S.later[id] <= now()).forEach((id) => delete S.later[id]);
  runAllowed();
}

function settle(c) {
  c.resultState = ISSUES[c.issue].result;
  say(`${label(c)}: ${ISSUES[c.issue].done}.`);
}

function saveBackup(by, tested) {
  S.backup = by;
  S.tested = tested || '';
  const missing = by === 'none' || by === 'unsure';
  const keep = S.issues.filter((id) => id !== 'shop-backup' && id !== 'restore-test');
  const add = missing ? ['shop-backup'] : ['restore-test'];
  S.issues = tested && !missing ? keep : [...add, ...keep];
  delete S.later['shop-backup'];
  delete S.closed['restore-test'];
  delete S.closed['shop-backup'];
  if (!missing) S.closed['shop-backup'] = 'You answered this';
  if (!missing && tested) S.closed['restore-test'] = 'You tested it';
}

function reached() {
  S.reachable = true;
  S.notChecked = [];
  S.issues = S.issues.filter((id) => id !== 'shop-unreachable');
  S.closed['shop-unreachable'] = `Back at ${clock(now())}, out of reach since ${since()}`;
  S.events.unshift({ at: now(), text: 'Reached shop again', issue: 'shop-unreachable',
    label: S.closed['shop-unreachable'] });
  runAllowed();
}
