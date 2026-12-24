// app.js: routes, events, focus and the prototype controls.
const $ = (sel) => document.querySelector(sel);
const PAGES = { home: pageHome, issues: pageIssues, issue: pageIssue, changes: pageChanges,
  permission: pagePermission, setup: pageSetup, databases: pageDatabases, ask: pageAsk,
  settings: pageSettings, advanced: pageAdvanced };

function route() {
  const [path, query] = location.hash.slice(1).split('?');
  const [page, arg = ''] = path.split('/');
  const wanted = new URLSearchParams(query || '').get('state');
  return { page: PAGES[page] ? page : 'home', arg, wanted: SCENARIOS[wanted] ? wanted : '' };
}

function say(text) {
  $('#live').textContent = '';
  setTimeout(() => { $('#live').textContent = text; }, 60);
}

// A message with a button stays until you close it. A plain one goes after 6 seconds.
let toastTimer = 0;
function toast(text, action) {
  const el = $('#toast');
  el.innerHTML = `<p>${esc(text)}</p>${action ? btn(action, 'toast') : ''}
    <button type="button" class="btn quiet" id="toast-close" data-act="closeToast">Close${
  about('message')}</button>`;
  el.hidden = false;
  say(text);
  clearTimeout(toastTimer);
  if (!action) toastTimer = setTimeout(() => { el.hidden = true; }, 6000);
}

// render: draws the whole frame again and gives focus and open sections back.
function render(focusSel) {
  const { page, arg } = route();
  const held = $('#app').contains(document.activeElement) ? document.activeElement.id : '';
  const open = [...document.querySelectorAll('main details[open]')].map((d) => d.id);
  const typed = $('#ask-text') ? $('#ask-text').value : '';
  $('#app').innerHTML = frame(page, arg, PAGES[page](arg));
  open.forEach((id) => { if (id && $(`#${id}`)) $(`#${id}`).open = true; });
  if ($('#ask-text')) $('#ask-text').value = typed;
  document.title = `${$('main h1').textContent} · shop · pg_sage`;
  const target = (focusSel && $(focusSel)) || (held && document.getElementById(held))
    || ((held || focusSel) && $('main h1'));
  if (target) target.focus({ preventScroll: !focusSel });
  drawControls();
}

function drawControls() {
  $('#proto-name').textContent = SCENARIOS[S.key].name;
  // An outage is told in minutes, so it ends before a day can pass.
  $('#proto-skip').disabled = Boolean(activeIncident());
  $('#proto-states').innerHTML = Object.entries(SCENARIOS).map(([k, s]) => `<button type="button"
    id="state-${k}" data-state-key="${k}" aria-pressed="${k === S.key}">${
  s.name}</button>`).join('');
}

// cardFocus: after a decision, stay on the card; if it is gone, go to the next one.
const headOf = (id) => ['card', 'wait', 'perm'].map((s) => `#${s}-${id}`).find((s) => $(s));
function afterDecision(id, from) {
  const cards = [...document.querySelectorAll('[data-card]')].map((el) => el.dataset.card);
  const next = cards[cards.indexOf(id) + 1] || cards[cards.indexOf(id) - 1];
  render();
  const target = from === 'issue' ? 'main h1' : headOf(id) || headOf(next) || 'main h1';
  $(target).focus();
}

function setAside(id, map, value) {
  S[map][id] = value;
  afterDecision(id, route().page);
  const until = map === 'later' && (isNow(id) ? clock(value) : dayName(value));
  toast(until ? `Set aside until ${until}.` : 'pg_sage will not ask about this table again.',
    button(until ? 'Bring it back' : 'Ask me again', 'bringBack', id, issueOf(id).title));
}

function dialog({ title, lines, yes, act, arg = '', no, style = 'danger-main' }) {
  const el = $('#ask-first');
  el.innerHTML = `<h2 id="ask-first-title">${esc(title)}</h2>
    <div id="ask-first-text">${lines.map((t) => `<p>${esc(t)}</p>`).join('')}</div>
    <div class="btns"><button type="button" class="btn ${style}" id="dialog-yes"
    data-act="${act}" data-arg="${arg}">${yes}</button><button type="button" class="btn"
    id="dialog-no" data-act="closeDialog">${no}</button></div>`;
  el.showModal();
  $('#dialog-no').focus();
}

async function copyText(text, el, done = 'Copied.') {
  try {
    await navigator.clipboard.writeText(text);
  } catch (err) {
    const box = document.createElement('textarea');
    box.value = text;
    document.body.append(box);
    box.select();
    document.execCommand('copy');
    box.remove();
    el.focus();
  }
  toast(done);
}

const ACTIONS = {
  approve(id) {
    if ($('#ask-first').open) $('#ask-first').close();
    start(id, 'you');
    afterDecision(id, route().page);
  },
  // confirm: what cannot be undone is asked once more, with the words of the catalogue.
  confirm(id) {
    const { do: op, confirm } = issueOf(id).buttons.find((b) => b.confirm);
    dialog({ ...confirm, act: 'approve', arg: id,
      style: op === 'end_session' ? 'danger-main' : 'main' });
  },
  later(id) {
    setAside(id, 'later', isNow(id) ? new Date(now().getTime() + 3600000) : plusDays(7));
  },
  never(id) { setAside(id, 'never', true); },
  bringBack(id) {
    delete S.later[id];
    delete S.never[id];
    S.asked[id] = true;
    $('#toast').hidden = true;
    render('main h1');
    say(`Back on your list: ${issueOf(id).title}.`);
  },
  undo(id) { undo(latest(id)); afterDecision(id, route().page); },
  // cancel: takes back a planned change, or the moment at which pg_sage would end a session alone.
  cancel(id) {
    const c = latest(id);
    if (c && c.runState === 'scheduled') S.changes.splice(S.changes.indexOf(c), 1);
    S.asked[id] = true;
    afterDecision(id, route().page);
    say(`Cancelled. ${issueOf(id).title}. It waits for you again.`);
  },
  copy(id, el) { copyText($(`#${id}`).textContent, el); },
  copyAgent(id, el) { copyText(AGENT_TEXT, el, 'Copied. Paste it into your coding agent.'); },
  tested() {
    saveBackup(S.backup, dayName(now()));
    afterDecision('restore-test', route().page);
    toast('Saved. pg_sage reminds you to test again in 3 months.',
      button('I did not test it', 'notTested', '', 'take the answer back'));
  },
  notTested() {
    saveBackup(S.backup, '');
    $('#toast').hidden = true;
    render('main h1');
    say('Taken back. The backup of shop is not tested.');
  },
  checkAgain() {
    S.tries += 1;
    if (S.tries > 1) reached();
    render('main h1');
    toast(S.reachable ? 'shop answers again.' : `Still no answer from shop at ${clock(now())}.`);
  },
  confirmStopAll() {
    dialog({ title: 'Stop all changes on shop?', lines: ['pg_sage starts nothing new and stops '
      + 'what is running.', 'Your database stays online. Undo still works.'],
    yes: 'Stop all changes', act: 'stopAll', no: 'Go back' });
  },
  stopAll() {
    $('#ask-first').close();
    S.stopped = true;
    S.stoppedAt = now();
    const n = cancelChanges(['running', 'scheduled'], 'you stopped all changes');
    render('#top-resume-changes');
    say(`All changes are stopped.${n ? ` ${n} running or planned ${n === 1 ? 'change was'
      : 'changes were'} stopped.` : ''}`);
  },
  allowAll() { S.stopped = false; runAllowed(); render('#top-stop-all-changes');
    say('Changes are allowed again.'); },
  // The button on a card only leads to the control. It never lifts the stop by itself.
  toResume() { $('#top-resume-changes').focus(); },
  showCommand() {
    $('#dba').open = true;
    $('#sql-run').focus();
  },
  answerBackup(by) {
    saveBackup(by, '');
    render('main h1');
    toast(by === 'unsure' ? 'Saved. The issue page shows how to find out.'
      : 'Saved. Next, pg_sage asks for a test restore.');
  },
  closeDialog() { $('#ask-first').close(); },
  closeToast() { $('#toast').hidden = true; $('main h1').focus({ preventScroll: true }); },
  menu() { S.menu = !S.menu; render(S.menu ? '#nav-home' : '#menu'); },
  declineOffer() { S.offerDeclined = true; afterDecision('offer', route().page);
    toast('Fine. pg_sage asks again in 30 days.'); },
  saveLevel: askLevel,
  raise: saveLevel,
  checkAccess() {
    S.access = true;
    runAllowed();
    render('main h1');
    say('pg_sage has the access it needs.');
  },
  saveBackup(from) {
    const by = S.form.backup || S.backup;
    if (!by) return fail('backup', '#backup-host', 'Choose one answer first.');
    const tested = S.form.tested ? S.form.tested === 'yes' : Boolean(S.tested);
    saveBackup(by, tested ? S.tested || 'in the last 3 months' : '');
    if (from !== 'issue') return go('#setup/4');
    S.form = {};
    render('main h1');
    return toast('Saved.');
  },
  saveReach(anyway) {
    const reach = S.form.reach || S.reach || 'chat';
    const wrong = reachErrors(reach)[0];
    if (wrong) return fail(wrong.key, `#${wrong.id}`, wrong.text);
    if (/\/fail$/.test(S.chatUrl) && reach === 'chat' && anyway !== 'anyway') {
      return fail('test', '#form-error', TEST_FAILED);
    }
    S.reach = reach;
    go('#home');
    const how = anyway ? 'Saved without a passed test.'
      : `The test arrived ${reach === 'chat' ? 'at Slack' : 'by email'}.`;
    return later(100, () => toast(reach === 'none'
      ? 'Saved. pg_sage shows problems only on this page.'
      : `${how} You get a message like this when something needs you now, and when it is over.`));
  },
  ask(key) { addAnswer(QUESTIONS[key][0], QUESTIONS[key][1](), `#q-${key}`); },
};

// askLevel: more permission asks once more. Less permission is saved at once.
function askLevel(scope) {
  const level = S.form.level || S.level;
  if (level !== 'act' || S.level === 'act') return saveLevel(scope);
  const week = learned() ? '' : `After the learning week, from ${learningEnds()}, `
    + 'it also adds indexes and changes the cleanup settings of tables.';
  return dialog({ title: 'Let pg_sage do safe things alone in shop?', lines: [learned()
    ? 'From now on it cleans up tables, adds indexes and changes the cleanup settings of tables.'
    : 'From now on it cleans up tables and refreshes their numbers.', week,
  'It tells you about each change, and it still asks about the rest.'].filter(Boolean),
  yes: 'Save', act: 'raise', arg: scope, no: 'Go back', style: 'main' });
}

function saveLevel(scope) {
  if ($('#ask-first').open) $('#ask-first').close();
  S.level = S.form.level || S.level;
  const { on, minutes } = stuckChoice();
  S.stuckOn = S.level === 'act' && on;
  S.stuckMinutes = minutes;
  S.permissionSaved = true;
  S.settings.when = formHours();
  S.form = {};
  const held = S.level === 'watch' ? cancelChanges(['scheduled'], 'you chose Watch only') : 0;
  runAllowed();
  watchStuck();
  if (scope === 'setup') return go('#setup/5');
  render('main h1');
  return toast(`Saved: ${PERMISSIONS[S.level][0]}.${held ? ` ${held} planned ${held === 1
    ? 'change does' : 'changes do'} not run.` : ''}`);
}

function fail(error, focus, text) {
  S.form.error = error;
  render(focus);
  say(text);
}
function go(hash) {
  S.form = {};
  location.hash = hash;
}
function addAnswer(q, a, focus) {
  S.chat.push({ q, a });
  render(focus);
  say(a);
}

function onClick(e) {
  const state = e.target.closest('[data-state-key]');
  if (state) {
    load(state.dataset.stateKey);
    $('#toast').hidden = true;
    history.replaceState(null, '', location.hash.split('?')[0] || '#home');
    render();
    $(`#${state.id}`).focus();
    return say(`Prototype state: ${SCENARIOS[S.key].name}.`);
  }
  if (e.target.closest('#skip')) {
    e.preventDefault();
    return $('main h1').focus();
  }
  if (e.target.closest('#nav-advanced > summary')) navOpen = !$('#nav-advanced').open;
  // A link to the page you are on does not change the address, so close the menu here.
  const same = e.target.closest('#nav a, #brand');
  if (same && same.getAttribute('href') === location.hash) return onHash();
  const el = e.target.closest('[data-act]');
  return el && ACTIONS[el.dataset.act](el.dataset.arg, el);
}

function onChange(e) {
  const { pick, set } = e.target.dataset;
  if (set) {
    S.settings[set] = e.target.value;
    render();
    return toast('Saved.');
  }
  if (!pick) return undefined;
  if (pick === 'mailHost') {
    S.mail.host = e.target.value;
    delete S.form.error;
    return render();
  }
  const read = { stuckMinutes: Number(e.target.value), stuckOn: e.target.checked };
  S.form[pick] = pick in read ? read[pick] : e.target.value;
  delete S.form.error;
  return render();
}

function onKey(e) {
  if (e.key === 'Escape' && S.menu) ACTIONS.menu();
}

function onHash() {
  const { wanted } = route();
  if (wanted) load(wanted);
  if ($('#ask-first').open) $('#ask-first').close();
  S.menu = false;
  S.form = {};
  $('#toast').hidden = true;
  render('main h1');
  window.scrollTo(0, 0);
}

document.addEventListener('click', onClick);
document.addEventListener('change', onChange);
document.addEventListener('keydown', onKey);
document.addEventListener('input', (e) => {
  const { type } = e.target.dataset;
  if (!type) return;
  const [group, key] = type.split('.');
  if (key) S[group][key] = e.target.value.trim();
  else S[group] = e.target.value.trim();
});
document.addEventListener('submit', (e) => {
  e.preventDefault();
  const text = $('#ask-text').value.trim();
  if (!text) return;
  $('#ask-text').value = '';
  addAnswer(text, answer(text), '#ask-text');
});
$('#proto-skip').addEventListener('click', () => { skipDay(); render(); });
window.addEventListener('hashchange', onHash);
$('#proto-more').open = window.innerWidth > 767;
load(route().wanted || 'plan');
render();
