// setup.js: the permission control and setup in five steps.
const VERDICT_TEXT = { run: 'Does it, then tells you', ask: 'Asks you first',
  tell: 'Tells you only',
  refuse: 'On hold' };

function radios(name, options, chosen, act) {
  return Object.entries(options).map(([key, [title, text]]) => `<label class="choice"
    for="${name}-${key}"><input type="radio" id="${name}-${key}" name="${name}" value="${key}"
    data-pick="${act || name}" ${chosen === key ? 'checked' : ''}><span><strong>${title}</strong>
    <span>${text}</span></span></label>`).join('');
}

function verdictTable(level) {
  const { on, minutes } = stuckChoice();
  const rows = KINDS.map(([kind, text]) => {
    const [verdict, code] = S.stopped || !S.reachable ? planned(kind, level, on)
      : decide(kind, level, on);
    const word = !S.access && level !== 'watch' ? planned(kind, level, on)[0] : verdict;
    const wait = level === 'act' && word === 'ask' && code === 'learning_week' ? ' this week' : '';
    const does = kind === 'stuck_work' && word === 'run'
      ? `Does it after ${minutes} minutes, then tells you` : VERDICT_TEXT[word] + wait;
    return `<tr><th scope="row">${text}</th><td class="v-${word}">${does}</td></tr>`;
  });
  return `<table class="verdicts"><caption>What this means for shop</caption><thead><tr>
    <th scope="col">Kind of change</th><th scope="col">pg_sage</th></tr></thead><tbody>${
  rows.join('')}</tbody></table>${S.access ? '' : `<p class="reason">pg_sage cannot change your
    tables yet. <a id="perm-access" href="#setup/2">Give access</a></p>`}`;
}

// planned: what the position means once pg_sage is allowed and able to work.
function planned(kind, level, stuckOn = S.stuckOn) {
  if (level === 'watch') return ['tell', ''];
  return level === 'ask' ? ['ask', ''] : decideAct(kind, stuckOn);
}

// stuckChoice: what the form shows now, saved or not.
const stuckChoice = () => ({ on: S.form.stuckOn === undefined ? S.stuckOn : S.form.stuckOn,
  minutes: S.form.stuckMinutes || S.stuckMinutes });

function isUnsaved(level) {
  const { on, minutes } = stuckChoice();
  return S.permissionSaved && (level !== S.level || formHours() !== S.settings.when
    || (level === 'act' && (on !== S.stuckOn || minutes !== S.stuckMinutes)));
}

function learningHtml() {
  if (learned()) {
    return `<section class="panel learn"><h2>Learning week</h2>
      <p>Finished. pg_sage knows what is normal
      for shop.</p></section>`;
  }
  const days = Array.from({ length: 7 }, (_, i) => `<i class="${i < S.day ? 'on' : ''}"></i>`);
  return `<section class="panel learn"><div><h2>Learning week: day ${S.day} of 7</h2>
    <div class="days" aria-hidden="true">${days.join('')}</div></div>
    <p>pg_sage learns what is normal for shop. The week ends on ${learningEnds()}. Until then it
    does alone only routine cleanup, and only with “Do safe things and tell me”.</p></section>`;
}

function stuckHtml(level) {
  const off = level !== 'act';
  const { on, minutes } = stuckChoice();
  const options = [5, 10, 30].map((n) => `<option value="${n}" ${minutes === n ? 'selected'
    : ''}>${n} minutes</option>`).join('');
  return `<fieldset class="panel opt"><legend>Stuck work</legend>
    <label class="check" for="stuck-on"><input type="checkbox" id="stuck-on" data-pick="stuckOn" ${
  on ? 'checked' : ''} ${off ? 'disabled' : ''}><span>Stop stuck work by itself</span>
    </label><label for="stuck-min">after<span class="sr"> how many minutes</span></label>
    <select id="stuck-min" data-pick="stuckMinutes" ${off ? 'disabled' : ''}>${options}</select>
    <p class="note">${off ? 'Only with “Do safe things and tell me”.'
    : 'The stopped session loses what it had not saved.'}</p></fieldset>`;
}

// hoursHtml: the same choice as in Settings, but here it waits for Save like the rest of the form.
const formHours = () => S.form.when || S.settings.when;
function hoursHtml() {
  const [title, options, note] = CHOICES.when;
  return `<div class="panel opt set"><div><label for="perm-when">${title}</label>
    <p>${note}</p></div>
    <select id="perm-when" data-pick="when">${Object.entries(options).map(([v, t]) => `
    <option value="${v}" ${formHours() === v ? 'selected' : ''}>${t}</option>`).join('')}
    </select></div>`;
}

function permissionForm(scope) {
  const level = S.form.level || S.level;
  return `<div class="perm"><div><fieldset class="choices"><legend>${scope === 'setup'
    ? 'Choose one. You can change it at any time.' : 'Choose one'}</legend>${
    radios('level', { watch: PERMISSIONS.watch, ask: PERMISSIONS.ask,
    act: PERMISSIONS.act }, level)}
    </fieldset>${stuckHtml(level)}${scope === 'setup' ? '' : hoursHtml()}
    <div class="btns"><button type="button" id="${scope}-save-level" class="btn main"
      data-act="saveLevel" data-arg="${scope}">${scope === 'setup' ? 'Save and continue' : 'Save'}${
    about('permission')}</button>${isUnsaved(level) ? '<p class="unsaved">Not saved yet.</p>' : ''}
    </div></div>
    <div>${verdictTable(level)}
    <section class="panel"><h2>pg_sage always asks before it does this</h2>
    <ul class="always">${ALWAYS_ASK.map((t) => `<li>${t}</li>`).join('')}</ul>
    </section></div></div>`;
}

function pagePermission() {
  return `<h1 tabindex="-1">What may pg_sage do in shop?</h1>
    <p class="lead">Now: <strong id="level-now">${PERMISSIONS[S.level][0]}</strong>. ${
  PERMISSIONS[S.level][1]}</p>
    ${offerIsDue() ? cardHtml(permissionOffer(), 'perm') : ''}
    ${learningHtml()}${permissionForm('perm')}${S.access ? '' : accessPanel()}`;
}

// The same script as in setup step 2, with the sentences that stand beside it.
const ACCESS_FACTS = `<li><strong>pg_sage can then also read and change the rows in these
  tables.</strong> Every owner of a table can</li>
  <li>It does not make pg_sage an administrator: the new role shop_owner has no such rights</li>`;
function accessPanel() {
  return `<section class="panel access" aria-labelledby="access-h"><h2 id="access-h">pg_sage may
    not change your tables yet</h2><p>Run this script once as the user <code>postgres</code>.</p>
    <ul class="always">${ACCESS_FACTS}</ul>${sqlBlock('access-sql', 'Script for shop', ACCESS_SQL)}
    ${btns([button('I ran it, check again', 'checkAccess', '', '')], 'perm')}</section>`;
}

function permissionOffer() {
  const card = offerCard();
  return { ...card, Todo: 'Choose “Do safe things and tell me” below, then save.',
    Buttons: [card.Buttons[1]] };
}

function setupNav(n) {
  return `<ol class="setup-steps" aria-label="Setup steps">${setupSteps()
    .map(([title, ok], i) => `<li>
    <a id="setup-go-${i + 1}" href="#setup/${i + 1}" ${i + 1 === n ? 'aria-current="step"' : ''}>
    <span class="num ${ok ? 'ok' : ''}">${ok ? icon('ok') : i + 1}</span><span>${title}<span
    class="sr">${ok ? ', done' : ', not done'}</span></span></a></li>`).join('')}</ol>`;
}

function pageSetup(arg) {
  const steps = setupSteps();
  const next = steps.findIndex(([, ok]) => !ok) + 1;
  const n = Math.min(5, Math.max(1, Number(arg) || next || 1));
  const body = [stepConnect, stepAccess, stepBackup, stepPermission, stepReach][n - 1]();
  return `<p class="crumb">Setup, step ${n} of 5</p>${setupNav(n)}${body}`;
}

const after = (n) => link('Continue', n > 5 ? '#home' : `#setup/${n}`, '', 'main');
function stepConnect() {
  return `<h1 tabindex="-1">pg_sage is connected to shop</h1>
    <p class="lead">Postgres 17, 124 MB, 5 tables.
      pg_sage can read what it needs for its checks.</p>
    ${btns([after(2)], 'setup')}`;
}

function stepAccess() {
  if (S.access) {
    return `<h1 tabindex="-1">pg_sage has the access it needs</h1>
      <p class="lead">It can do the changes
      that you allow. What it may do is your choice in step 4.</p>${btns([after(3)], 'setup')}
      ${takeBack()}`;
  }
  return `<h1 tabindex="-1">pg_sage may not change your tables yet</h1>
    <p class="lead">It can find problems, but not fix them. Run this script once as the user
      <code>postgres</code>.</p>
    <div class="two">${sqlBlock('access-sql', 'Script for shop', ACCESS_SQL)}
    <div><section><h2>What it allows</h2><ul><li>Add and remove indexes on your 5 tables</li>
    <li>Change the cleanup settings of these tables</li><li>Stop a session that holds up others</li>
    </ul></section><section><h2>What to know</h2><ul>
    ${ACCESS_FACTS}
    <li>What pg_sage may do with this access is your choice in step 4</li>
    <li>The user postgres keeps all its rights</li>
    </ul></section>
    </div></div>${btns([button('I ran it, check again', 'checkAccess', '', '', 'main'),
    link('Skip for now', '#setup/3', 'pg_sage will only tell you what to fix',
    'quiet')], 'setup')}`;
}

function takeBack() {
  return `<details id="take-back"><summary>Take the access back</summary>${
    sqlBlock('back-sql', 'Script to take it back', ACCESS_BACK_SQL)}</details>`;
}

function stepBackup() {
  const by = S.form.backup || S.backup;
  const tested = S.form.tested || (S.tested ? 'yes' : 'no');
  const has = by === 'host' || by === 'own';
  return `<h1 tabindex="-1">Who backs this up?</h1>
    <p class="lead">pg_sage cannot see backups made outside the database, so it asks you.</p>
    <fieldset class="choices pairs"><legend>Who makes backups of shop?</legend>${
  radios('backup', BACKUP_BY, by)}</fieldset>
    ${has ? `<fieldset class="choices pairs"><legend>Have you restored one to test it?</legend>${
    radios('tested', { yes: ['Yes', 'In the last 3 months.'],
      no: ['No, or longer ago', 'pg_sage puts a test restore on your plan.'] }, tested)}</fieldset>`
    : ''}
    ${S.form.error === 'backup' ? '<p class="error" id="form-error">Choose one answer first.</p>'
    : ''}
    ${btns([button('Save and continue', 'saveBackup', '', '', 'main'),
    link('Skip for now', '#setup/4', 'Home keeps asking', 'quiet')], 'setup')}`;
}

function stepPermission() {
  return `<h1 tabindex="-1">What may pg_sage do in shop?</h1><p class="lead">Most people start with
    “Ask me first”. It asks from the first minute.</p>${permissionForm('setup')}`;
}

const REACH = {
  chat: ['Slack', 'Messages go to one channel.'],
  email: ['Email', 'pg_sage needs a mail server for this.'],
  none: ['Only on this page', 'Nobody is told when shop goes down at night.'],
};
const MAIL_HOSTS = { gmail: 'Gmail', ses: 'Amazon SES', other: 'Other' };
const TEST_FAILED = 'The test did not arrive: Slack does not know this address.';
const NEEDED = /\S/;

// reachFields: key, id, label, type, where it is kept, hint, error text, pattern.
function reachFields(reach) {
  const url = ['url', 'reach-url', 'Address of pg_sage', 'url', 'publicUrl',
    'Links in messages start with it.', 'Enter the whole address, for example '
    + 'https://sage.example.com.', /^https?:\/\/[^\s/]+\S*$/];
  if (reach === 'chat') {
    return [['chat', 'reach-to', 'Webhook address from Slack', 'url', 'chatUrl',
      'In Slack, add “Incoming webhooks” to the channel and copy the address.',
      'Enter the whole address. It starts with https://hooks.slack.com/.',
      /^https:\/\/hooks\.slack\.com\/\S+$/], url];
  }
  if (reach !== 'email') return [];
  const { host } = S.mail;
  const server = { gmail: [], ses: [['region', 'reach-region', 'Region', 'text', 'mail.region',
    'For example eu-west-1.', 'Enter the region.', NEEDED]],
  other: [['server', 'reach-server', 'Mail server', 'text', 'mail.server', '',
    'Enter the name of the mail server.', NEEDED], ['port', 'reach-port', 'Port', 'text',
    'mail.port', '', 'Enter a number, for example 587.', /^\d{2,5}$/]] }[host];
  return [['email', 'reach-to', 'Your address', 'email', 'email', '',
    'Enter an address with an @, like you@example.com.', /^[^\s@]+@[^\s@]+$/], ...server,
  ['user', 'reach-user', 'User', 'text', 'mail.user', '', 'Enter the user of the mail server.',
    NEEDED],
  ['pass', 'reach-pass', 'Password', 'password', 'mail.pass', host === 'gmail'
    ? 'Use an app password, not your normal one.' : '', 'Enter the password.', NEEDED], url];
}

const typedIn = (path) => path.split('.').reduce((o, k) => o[k], S);
function reachErrors(reach) {
  return reachFields(reach).filter(([, , , , path, , , ok]) => !ok.test(typedIn(path)))
    .map(([key, id, , , , , text]) => ({ key, id, text }));
}

function fieldHtml([key, id, title, type, path, hint, error]) {
  const bad = S.form.error === key;
  const notes = [hint ? `${id}-hint` : '', bad ? 'form-error' : ''].filter(Boolean).join(' ');
  return `<div class="field"><label for="${id}">${title}</label><input id="${id}" type="${type}"
    autocomplete="off" data-type="${path}" value="${esc(typedIn(path))}" ${
  bad ? 'aria-invalid="true"' : ''} ${notes ? `aria-describedby="${notes}"` : ''}>${
  bad ? `<p class="error" id="form-error">${error}</p>` : ''}${
  hint ? `<p class="note" id="${id}-hint">${hint}</p>` : ''}</div>`;
}

function mailServerHtml() {
  return `<div class="field"><label for="reach-host">Mail server</label>
    <select id="reach-host" data-pick="mailHost">${Object.entries(MAIL_HOSTS).map(([k, t]) => `
    <option value="${k}" ${S.mail.host === k ? 'selected' : ''}>${t}</option>`).join('')}
    </select></div>`;
}

function stepReach() {
  const reach = S.form.reach || S.reach || 'chat';
  const [to, ...rest] = reachFields(reach).map(fieldHtml);
  const failed = S.form.error === 'test';
  const save = reach === 'none' ? 'Finish' : failed ? 'Try again' : 'Send a test and finish';
  return `<h1 tabindex="-1">Where can pg_sage reach you?</h1><p class="lead">You get a message when
    something needs you now, and when it is over. The rest comes in one weekly note.</p>
    <div class="perm"><fieldset class="choices"><legend>Send messages by</legend>${
  radios('reach', REACH, reach)}</fieldset>
    <div class="fields">${to || ''}${reach === 'email' ? mailServerHtml() : ''}${rest.join('')}${
  failed ? `<p class="error" id="form-error" tabindex="-1">${TEST_FAILED}</p>` : ''}</div></div>
    ${btns([button(save, 'saveReach', '', '', 'main'),
    ...(failed ? [button('Save anyway', 'saveReach', 'anyway', '')] : []),
    link('Skip for now', '#home', 'you only see problems on this page', 'quiet')], 'setup')}`;
}
