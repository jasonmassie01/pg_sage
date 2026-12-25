// more.js: Databases, Ask, Settings and the Advanced stub.
function pageDatabases() {
  const h = getHome();
  const word = { act_now: 'Act now', to_plan: 'Things to plan', all_clear: 'All clear',
    cant_tell: 'Can\'t tell' }[h.state];
  const backups = h.tiles[0];
  const rows = [['State', `<a id="db-home" href="#home">${word}</a>`],
    ['Open issues', `<a id="db-issues" href="#issues" data-db-issues>${openIds().length}</a>`],
    ['Permission', `<a id="db-permission" href="#permission">${PERMISSIONS[S.level][0]}</a>`],
    ['Backups', esc(backups.text)], ['Size', '124 MB, 5 tables'], ['Version', 'Postgres 17'],
    ['Last answer', h.as_of]];
  return `<h1 tabindex="-1">Databases</h1><p class="lead">pg_sage looks after 1 database.</p>
    <section class="panel db" aria-labelledby="db-shop"><h2 id="db-shop">shop</h2>
    <dl class="facts">${
  rows.map(([k, v]) => `<div><dt>${k}</dt><dd>${v}</dd></div>`).join('')}</dl>
    ${btns([link('Open setup', '#setup/1', 'shop')], 'db')}</section>`;
}

const count = (n, word) => `${n} ${word}${n === 1 ? '' : 's'}`;
const titles = (ids) => `${ids.slice(0, 3).map((id) => issueOf(id).title).join('. ')}.`;
// The ten questions that need no model. Each answer uses the same data as Home.
const QUESTIONS = {
  ok: ['Am I OK?', () => getHome().sentence],
  next: ['What should I do next?', () => {
    const c = getHome().cards.find((x) => x.Kind !== 'change');
    return c ? `${c.Title}. ${c.Todo}` : NOTHING_TO_DO;
  }],
  slow: ['Is something slow?', () => {
    const ids = openIds().filter((id) => ISSUES[id].area === 'Speed');
    if (!S.reachable) return getHome().sentence;
    if (ids.length) return `pg_sage found ${things(ids.length)} about speed. ${titles(ids)}`;
    return S.notChecked.length ? 'pg_sage needs a day of activity to tell.'
      : 'pg_sage sees nothing slow.';
  }],
  space: ['How much space is left?', () => (S.reachable
    ? '38 GB is left, and it is not shrinking.' : getHome().sentence)],
  backup: ['Are my backups OK?', () => (S.reachable && backupUnknown()
    ? 'pg_sage does not know who backs this up. Setup has this question.'
    : getHome().tiles[0].text)],
  last: ['Did the last change help?', () => {
    const c = S.changes[0];
    if (!c) return 'pg_sage has not changed anything here yet.';
    const end = c.runState === 'done' && ISSUES[c.issue].result === c.resultState
      ? ` ${ISSUES[c.issue].resultText}` : '';
    return `${changeText(c)}, ${when(c.at)}: ${label(c)}.${end}`;
  }],
  waiting: ['What waits for my yes?', () => {
    const ids = waitingIds();
    return ids.length ? `${count(ids.length, 'change')} ${ids.length === 1 ? 'waits' : 'wait'} for `
      + `you: ${titles(ids)}` : 'Nothing waits for you.';
  }],
  week: ['What changed this week?', () => {
    const done = S.changes.filter((c) => c.runState === 'done' && now() - c.at < 7 * DAY);
    const by = (r) => done.filter((c) => c.resultState === r).length;
    return done.length ? `pg_sage made ${count(done.length, 'change')} in 7 days. Helped: ${
      by('helped')}. Undone: ${by('undone')}. ${done.map(changeText).join('. ')}.`
      : 'Nothing was changed in 7 days.';
  }],
  alone: ['What may pg_sage do alone?', () => {
    const run = KINDS.filter(([k]) => planned(k, S.level)[0] === 'run').map(([, t]) => t);
    return run.length ? `${run.join('. ')}. It asks about the rest.`
      : `Nothing. Your choice is ${PERMISSIONS[S.level][0]}.`;
  }],
  told: ['Will you tell me if shop goes down?', () => (S.reach && S.reach !== 'none'
    ? `Yes. pg_sage writes to ${S.reach === 'chat' ? 'Slack' : 'your email'}, also when shop does `
      + 'not answer.' : 'No. You have not chosen where to reach you. Setup has this question.')],
};
// Typed text: the first pattern that fits wins.
const WORDS = [['backup', /\bback.?ups?\b|\brestor/i],
  ['space', /\bspace\b|\bdisks?\b|\b(is|getting|almost|nearly) full\b|\bstorage\b/i],
  ['told', /\btell me if\b|\bnotif|\bgoes? down\b/i],
  ['last', /\blast change\b|\bdid (it|this|that|the)\b.*\bhelp\b/i],
  ['waiting', /\bwait(s|ing)? for (me|my)\b|\bwhat('s| is)? wait|\bapprov|\bmy yes\b/i],
  ['week', /\bthis week\b|\bwhat changed\b|\blately\b/i],
  ['alone', /\balone\b|\bpermissions?\b|\ballowed to\b/i],
  ['slow', /\bslow(er|ly)?\b|\bfast(er)?\b|\bspeed\b/i],
  ['next', /\bnext\b|\bshould i\b|\bto do\b/i],
  ['ok', /\bok(ay)?\b|\bfine\b|\bwrong\b|\bhealthy\b|\bbroken?\b/i]];

function pageAsk() {
  const log = S.chat.map((m) => `<li><p class="q">${esc(m.q)}</p>
    <p class="a">${esc(m.a)}</p></li>`);
  return `<h1 tabindex="-1">Ask</h1>
    <p class="lead">No AI model is connected. You can still choose one of these questions.
    <a id="ask-connect" href="#advanced/all-settings">Connect a model</a></p>
    <div class="quick" role="group" aria-label="Common questions">${Object.entries(QUESTIONS).map(
    ([k, [q]]) => `<button type="button" class="btn" id="q-${k}" data-act="ask" data-arg="${k}">${q}
    </button>`).join('')}</div>
    <ul class="chat" role="log" aria-label="Answers">${log.join('')}</ul>
    <form id="ask-form" class="ask-form"><label for="ask-text">Your question</label><div>
    <input id="ask-text" type="text" autocomplete="off"><button class="btn main" id="ask-send"
    type="submit">Ask</button></div></form>`;
}

function answer(text) {
  const hit = WORDS.find(([, re]) => re.test(text));
  return hit ? QUESTIONS[hit[0]][1]()
    : 'pg_sage cannot answer this without an AI model. The ten questions above work without one.';
}

const CHOICES = {
  when: ['When changes may run', { any: 'At any time', night: 'Every day from 02:00 to 05:00' },
    'Act now work does not wait for this.'],
  weekly: ['Weekly note', { Monday: 'Monday', Friday: 'Friday', off: 'Off' },
    'Sent even when all is well.'],
  restore: ['Remind me to test a restore', { '3 months': 'Every 3 months',
    '6 months': 'Every 6 months' }, ''],
  limit: ['AI limit per day', { small: 'Small', normal: 'Normal', large: 'Large' },
    'Counts only when a model is connected.'],
  zone: ['Time zone', { 'Local time': 'Local time', UTC: 'UTC' }, ''],
};
function choiceRow(key) {
  const [title, options, note] = CHOICES[key];
  return `<div class="set"><div><label for="set-${key}">${title}</label>${note ? `<p>${note}</p>`
    : ''}</div><select id="set-${key}" data-set="${key}">${Object.entries(options).map(([v, t]) => `
    <option value="${v}" ${S.settings[key] === v ? 'selected' : ''}>${t}</option>`).join('')}
    </select></div>`;
}
function linkRow(id, title, value, href, text = 'Change') {
  return `<div class="set"><div><strong>${title}</strong><p>${esc(value)}</p></div>${href
    ? btn(link(text, href, title), `set-${id}`) : ''}</div>`;
}

function pageSettings() {
  const reach = S.reach ? REACH[S.reach][0] + (S.reach === 'email' && S.email ? `: ${S.email}` : '')
    : 'Not chosen yet';
  const share = 'Table names and query text. Texts and long numbers are removed.';
  const backup = S.backup ? BACKUP_BY[S.backup][0] : 'Not answered yet';
  const stuck = S.stuckOn ? `On, after ${S.stuckMinutes} minutes` : 'Off';
  return `<h1 tabindex="-1">Settings</h1><p class="lead">12 settings for shop. Each one is saved
    at once.</p>
    <section class="panel"><h2>Changes</h2>${linkRow('perm', 'What pg_sage may do',
    PERMISSIONS[S.level][0], '#permission')}${choiceRow('when')}${
  linkRow('stuck', 'Stop stuck work by itself', stuck, '#permission')}</section>
    <section class="panel"><h2>Messages</h2>${linkRow('reach', 'Where to reach you', reach,
    '#setup/5')}${choiceRow('weekly')}</section>
    <section class="panel"><h2>Backups</h2>${linkRow('backup', 'Who backs this up?', backup,
    '#setup/3')}${choiceRow('restore')}</section>
    <section class="panel"><h2>AI</h2>${linkRow('model', 'AI model',
    'Not connected. Everything on Home works without it.', '#advanced/all-settings', 'Connect')}${
  choiceRow('limit')}${linkRow('share', 'What is sent to the model', share, '')}
    </section>
    <section class="panel"><h2>People and time</h2>
    ${linkRow('people', 'Who can sign in', '1 person',
    '#advanced/people')}${choiceRow('zone')}</section>
    <p class="lead">Everything else is under Advanced, <a id="settings-all"
    href="#advanced/all-settings">All settings</a>.</p>`;
}

function pageAdvanced(key) {
  const item = [...ADVANCED, ...ACCOUNT].find(([k]) => k === key) || ADVANCED[0];
  return `<h1 tabindex="-1">${item[1]}</h1><p class="lead">This page keeps what it does in pg_sage
    today. It is not part of this prototype.</p>
    ${btns([link('Back to Home', '#home', '')], 'adv')}`;
}
