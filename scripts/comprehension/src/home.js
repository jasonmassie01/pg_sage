// home.js: stands in for GET /api/v1/home. It returns the fields of that answer: scope, state,
// sentence, note, checked, not_checked, cards (at most 4), more, aside, did, stepped_back, tiles,
// setup, permission, counts, banner, stopped, databases, as_of, refresh_s.
const URGENCY = { now: 'Act now', plan: 'Plan', tidy: 'Tidy up' };
const RANK = { now: 0, plan: 1, tidy: 2 };
const HORIZON = { 'this week': 0, 'this month': 1 };

function button(text, act, arg, about, style = '') {
  return { text, act, arg, about, style };
}
function link(text, href, about, style = '') {
  return { text, href, about, style };
}

const BACKUP_ANSWER = { 'My host does': 'host', 'My own script does': 'own',
  'Nobody, or not sure': 'unsure' };

// toButton: one button of the catalogue. `do` says which operation it stands for.
function toButton(id, issue, { label, do: op, confirm }) {
  const own = `#issue/${id}`;
  const make = {
    approve: () => button(label, confirm ? 'confirm' : 'approve', id, issue.plan),
    end_session: () => button(label, 'confirm', id, 'it holds up orders'),
    later: () => button(label, 'later', id, issue.title, 'quiet'),
    never: () => button(label, 'never', id, `${issue.table}, ${issue.title}`, 'quiet'),
    copy: () => button(label, 'copyAgent', id, issue.title),
    recheck: () => button(label, 'checkAgain', '', 'try to reach shop'),
    open: () => link(label, own, issue.title),
    answer: () => (BACKUP_ANSWER[label]
      ? button(label, 'answerBackup', BACKUP_ANSWER[label], 'back up shop')
      : id === 'restore-test' ? button(label, 'tested', '', 'the backup of shop')
        : link(label, '#setup/3', 'who backs up shop?')),
  }[op]();
  return make;
}

// first: the first button is the main one, unless it only puts the card away.
const first = (list) => list.map((b, i) => (i || b.style === 'quiet' ? b
  : { ...b, style: 'main' }));

function buttonsFor(id, issue) {
  const [verdict, code] = hasFix(id) ? decideIssue(id) : ['ask'];
  if (verdict !== 'ask') return first(heldButtons(id, issue, verdict, code));
  const list = issue.buttons.filter((b) => b.do !== 'later' || !isNow(id))
    .map((b) => toButton(id, issue, b));
  if (id === 'orders-stuck' && endsAlone()) {
    list.splice(1, 0, button('Cancel', 'cancel', id, 'pg_sage then asks you first'));
  }
  return first(list);
}

function heldButtons(id, issue, verdict, code) {
  const steps = link('Show the steps', `#issue/${id}`, issue.title);
  const wait = S.later[id] ? [] : [toButton(id, issue, { label: 'Not now', do: 'later' })];
  if (verdict === 'run' || code === 'away') return [steps];
  if (code === 'emergency_stop') {
    return [button('Resume changes', 'toResume', '', `for ${issue.title}`), steps];
  }
  return [code === 'watch_only'
    ? link('Change permission', '#permission', `so that pg_sage can ask about ${issue.title}`)
    : link('Give access', '#setup/2', `so that pg_sage can solve ${issue.title}`), steps, ...wait];
}

// heldWords: when pg_sage may not do it, the card says why and what to do instead.
function heldWords(id) {
  if (!hasFix(id)) return {};
  const [verdict, code] = decideIssue(id);
  if (verdict === 'ask') return {};
  const [Sure, Todo] = reasonOf(code);
  return { Sure: verdict === 'run' ? '' : Sure, Todo, Undo: '' };
}

// fit: over 50 words the undo sentence ends at its colon. The question and the page have the rest.
function fit(card) {
  const text = [card.Title, card.Effect, card.Doing, card.Todo, card.Undo, card.Sure].join(' ');
  return text.split(/\s+/).filter(Boolean).length > 50
    ? { ...card, Undo: card.Undo.replace(/:.*$/, '.') } : card;
}

function cardOf(id) {
  const issue = issueOf(id);
  const status = statusOf(id);
  const c = latest(id);
  const card = { ID: id, Kind: issue.urgency === 'now' ? 'incident' : 'issue', Database: 'shop',
    Urgency: issue.urgency, By: null, Horizon: issue.horizon, Title: issue.title,
    Effect: issue.effect, Doing: issue.doing, Todo: issue.todo, Who: issue.who,
    Sure: issue.sure, Undo: issue.undo, Names: issue.names,
    Buttons: buttonsFor(id, issue), Object: issue.object,
    status, ...heldWords(id) };
  if (!['working', 'checking', 'fixed'].includes(status.key)) return fit(card);
  return { ...card, ...runningWords(id, issue, c) };
}

const NOTHING_TO_DO = 'You don\'t need to do anything.';
const CHECKS = 'pg_sage checks for up to 3 days that it helps.';
function runningWords(id, issue, c) {
  const live = c && isLive(c);
  const doing = c && c.undoing ? 'pg_sage is undoing this change.'
    : c && c.runState === 'scheduled' ? 'pg_sage does this at 02:00, in your quiet hours.'
      : 'pg_sage is doing this now.';
  const details = link('Show details', `#issue/${id}`, issue.title);
  const after = !live && issue.checkCopy ? cardWords(id, issue.checkCopy) : {};
  return { Kind: 'change', Title: live ? issue.title : after.title || issue.done || issue.title,
    Effect: live && !c.undoing ? issue.effect : after.effect || '',
    Doing: live ? doing : issue.checking || CHECKS, Todo: NOTHING_TO_DO, Sure: '',
    Names: '',
    Undo: after.undo || '',
    Buttons: c && canUndo(c) ? [button('Undo', 'undo', id, issue.done), details]
      : c && c.runState === 'scheduled' ? [button('Cancel', 'cancel', id, issue.done), details]
        : [details] };
}

function offerCard() {
  const mine = S.changes.filter((c) => c.runState === 'done');
  const undone = mine.filter((c) => c.resultState === 'undone').length;
  return { ID: 'offer', Kind: 'setup', Database: 'shop', Urgency: '', Horizon: '',
    Title: 'pg_sage can do routine work alone now',
    Effect: `The learning week is over. Changes done: ${mine.length}. Undone: ${undone}.`,
    Doing: '', Todo: 'See what changes, then choose.', Who: 'you', Sure: '', Object: '',
    Undo: 'You can change it back at any time.', status: { key: 'open', text: 'Your choice' },
    Buttons: [link('See what changes', '#permission', 'permission for shop', 'main'),
      button('No thanks', 'declineOffer', '', 'ask again in 30 days', 'quiet')] };
}
const offerIsDue = () => learned() && S.level === 'ask' && !S.offerDeclined && S.access
  && S.changes.some((c) => c.runState === 'done');

// Order: Act now, then this week before this month, then time saved per day, then the oldest.
function sortedCards() {
  const order = Object.keys(ISSUES);
  const key = (id) => {
    const card = cardOfCopy(id);
    return [RANK[card.urgency], HORIZON[card.horizon] || 0, -(ISSUES[id].savedPerDay || 0),
      order.indexOf(id)];
  };
  return idsWith('open', 'waiting', 'working', 'checking').sort((a, b) => {
    const [x, y] = [key(a), key(b)];
    const i = x.findIndex((v, n) => v !== y[n]);
    return i < 0 ? 0 : x[i] - y[i];
  });
}

const things = (n) => `${n} ${n === 1 ? 'thing' : 'things'}`;
const urgencyOf = (id) => cardOfCopy(id).urgency;
function countText(ids) {
  const plan = ids.filter((id) => urgencyOf(id) === 'plan').length;
  const tidy = ids.filter((id) => urgencyOf(id) === 'tidy').length;
  return [plan ? `${things(plan)} to plan` : '', tidy ? `${plan ? tidy : things(tidy)} to tidy up`
    : ''].filter(Boolean).join(', ');
}

// notChecked: one plain sentence per area without a fresh answer.
const backupUnknown = () => !S.backup || S.backup === 'unsure';
function notChecked() {
  return S.reachable && backupUnknown()
    ? [...S.notChecked, 'pg_sage does not know who makes backups'] : S.notChecked;
}

function stateAndSentence(ids) {
  if (!S.reachable) {
    return ['cant_tell', `pg_sage cannot reach shop since ${since()}. Your app may be down.`];
  }
  if (idsWith('open', 'waiting', 'working').includes('orders-stuck')) {
    return ['act_now', `Something is wrong now. ${issueOf('orders-stuck').title}.`];
  }
  const calm = 'Nothing is broken right now.';
  const text = countText(ids);
  const plans = (list) => list.filter((id) => urgencyOf(id) === 'plan').length;
  if (plans(ids)) return ['to_plan', `${calm} ${text}${S.day === 1 ? ' so far' : ''}.`];
  const aside = plans(idsWith('later', 'never'));
  if (aside) return ['to_plan', `${calm} You set ${things(aside)} aside.`];
  if (plans(idsWith('working'))) {
    return ['to_plan', `${calm} pg_sage is working on one change.`];
  }
  if (notChecked().length) return ['cant_tell', `Nothing found so far. ${notChecked()[0]}.`];
  return ['all_clear', `All clear. ${text ? `${text}, when it suits you.` : NOTHING_TO_DO}`];
}

function noteOf(state) {
  if (!S.reachable) return 'Nothing in shop could be checked since then.';
  if (state === 'act_now') return `It started at ${since()}. pg_sage found the cause.`;
  const gaps = notChecked();
  const told = S.reach && S.reach !== 'none';
  const silent = told ? '' : ' Nobody is told when shop goes down at night.';
  if (gaps.length) return `${gaps.join('. ')}. The rest was checked.${silent}`;
  const all = 'Backups, space, speed and safety were checked.';
  return all + (told && state === 'all_clear' ? ' pg_sage tells you when something needs you.'
    : silent);
}

function bannerOf() {
  const id = activeIncident();
  if (!id) return null;
  const working = statusOf(id).key === 'working';
  return { issue_id: id, database: 'shop', working, since: since(),
    title: working ? ISSUES[id].banner : issueOf(id).title };
}

const STEP_BACK = { index_add: 'adds an index', table_settings: 'changes the settings of a table' };
function steppedBackTexts() {
  return Object.keys(STEP_BACK).filter((k) => S.level === 'act' && steppedBack(k)).map((k) => (
    `pg_sage asks again before it ${STEP_BACK[k]}. Two were undone in the last 30 days.`));
}

function getHome() {
  const ids = sortedCards();
  const lead = ids.filter((id) => urgencyOf(id) === 'now');
  const [state, sentence] = stateAndSentence(openIds());
  const cards = (lead.length ? lead : ids).slice(0, 4).map(cardOf);
  if (!lead.length && ids.length < 4 && offerIsDue()) cards.push(offerCard());
  const steps = setupSteps();
  const left = steps.findIndex(([, ok]) => !ok);
  return { scope: 'shop', state, sentence, note: noteOf(state), alarm: !S.reachable,
    checked: S.reachable ? 4 - notChecked().length : 0, not_checked: notChecked(), cards,
    more: ids.length - Math.min(ids.length, lead.length || 4),
    aside: idsWith('later', 'never').length, did: didList().slice(0, 3),
    stepped_back: steppedBackTexts(), tiles: ['Backups', 'Space', 'Speed', 'Safety'].map(tile),
    setup: left < 0 ? null : { done: steps.filter(([, ok]) => ok).length, of: 5,
      next: { step: left + 1, title: steps[left][0] } },
    permission: { level: S.level, learning: { day: Math.min(S.day, 8), of: 7 },
      offer: offerIsDue() },
    counts: { issues: openIds().length, waiting: waitingIds().length }, banner: bannerOf(),
    stopped: S.stopped ? { by: 'you', at: S.stoppedAt, fleet: false } : null, databases: [],
    as_of: S.reachable ? '1 minute ago' : `at ${since()}`,
    refresh_s: S.reachable && !lead.length ? 30 : 10 };
}

function didList() {
  const changes = S.changes.filter((c) => c.runState !== 'scheduled').map((c) => ({
    at: c.undoneAt || c.at, issue: c.issue, label: label(c), text: changeText(c) }));
  return [...S.events, ...changes].sort((a, b) => b.at - a.at);
}

const TILE_OK = {
  Space: '38 GB free. shop uses 124\u00a0MB.', Speed: 'No slow spots found.',
  Safety: 'No problem found in who can sign in.',
};
function tile(area) {
  const aside = idsWith('later', 'never').filter((id) => urgencyOf(id) === 'plan');
  const worst = [...openIds(), ...idsWith('working'), ...aside]
    .filter((id) => ISSUES[id].area === area)
    .sort((a, b) => RANK[urgencyOf(a)] - RANK[urgencyOf(b)])[0];
  const make = (state, word, text, href = '#issues') => ({ area, state, word, text, href });
  if (!S.reachable) {
    return make('unknown', 'Not checked', `No answer since ${since()}.`,
      area === 'Safety' ? '#issue/shop-unreachable' : '#issues');
  }
  if (area === 'Backups') return backupTile(make);
  const urgency = worst && urgencyOf(worst);
  if (area === 'Speed' && S.notChecked.length && urgency !== 'plan' && urgency !== 'now') {
    return make('unknown', 'Not checked', 'Needs a day of activity.');
  }
  if (urgency === 'tidy') {
    const n = openIds().filter((id) => ISSUES[id].area === area).length;
    return make('ok', 'OK', n ? `Nothing urgent. ${things(n)} to tidy up.` : TILE_OK[area]);
  }
  if (!worst) return make('ok', 'OK', TILE_OK[area]);
  return make(urgency, URGENCY[urgency], `${issueOf(worst).title}.${
    aside.includes(worst) ? ' You set this aside.' : ''}`, `#issue/${worst}`);
}

function backupTile(make) {
  if (backupUnknown()) {
    return make('unknown', 'Not known', 'We do not know who makes them.', '#setup/3');
  }
  if (S.backup === 'none') {
    return make('plan', 'Plan', 'You told us there are none.', '#issue/shop-backup');
  }
  const by = S.backup === 'host' ? 'Your host makes them' : 'Your own tool makes them';
  return S.tested ? make('ok', 'OK', `${by}. Restore tested ${S.tested}.`, '#settings')
    : make('plan', 'Plan', `${by}. No restore tested yet.`, '#issue/restore-test');
}

function setupSteps() {
  return [['Connect', true], ['Give access', S.access], ['Who backs this up?', S.backup !== null],
    ['What may pg_sage do?', S.permissionSaved], ['Where to reach you', S.reach !== null]];
}
