// pages.js: Home, Issues, one issue, Changes.
const STATE_ICON = { act_now: 'now', to_plan: 'plan', all_clear: 'ok', cant_tell: 'unknown' };

function pageHome() {
  const h = getHome();
  const id = activeIncident();
  const look = h.alarm ? 'act_now' : h.state; // the worst event must not look the calmest
  return `<section class="state state-${look}" ${id ? `data-incident="${id}"` : ''}
      data-state="${h.state}"><span class="state-icon">${icon(STATE_ICON[look])}</span>
      <div><h1 tabindex="-1">${esc(h.sentence)}</h1><p>${esc(h.note)}</p></div></section>
    ${setupBar(h.setup)}
    ${h.cards.length ? cardColumns(h) : calmColumns(h)}`;
}

function cardColumns(h) {
  const yours = h.cards.some((c) => c.Kind !== 'change');
  return `<div class="cols"><section aria-labelledby="todo-h"><h2 id="todo-h">${
    yours ? 'What to do' : 'What pg_sage is doing'}</h2>
    ${h.cards.map((c) => cardHtml(c)).join('')}${moreLine(h)}</section>
    <div class="aside">${didHtml(h)}${tilesHtml(h)}</div></div>`;
}

// calmColumns: nothing to do, so health comes first and there is no empty box.
function calmColumns(h) {
  return `<div class="cols calm">${tilesHtml(h)}<div>${didHtml(h)}</div></div>${moreLine(h)}`;
}

function moreLine(h) {
  const { aside } = h;
  const more = `${h.more} ${h.banner ? 'other' : 'more'} ${h.more === 1 ? 'issue' : 'issues'}`;
  const links = [h.more ? `<a id="home-more" href="#issues">${more}</a>` : '',
    aside ? `<a id="home-aside" href="#issues">Set aside: ${aside}</a>` : ''].filter(Boolean);
  return links.length ? `<p class="more">${links.join(' ')}</p>` : '';
}

function setupBar(setup) {
  if (!setup) return '';
  const { step, title } = setup.next;
  return `<section class="setup-bar" aria-labelledby="setup-h"><div><h2 id="setup-h">Setup: ${
    setup.done} of 5 done</h2><p>Next: ${title}</p></div>${
    btn(link('Continue setup', `#setup/${step}`, title), 'setup-bar')}</section>`;
}

function didHtml(h) {
  const rows = h.did.map((d) => `<li><a href="#issue/${d.issue}">${esc(d.text)}</a>
    <span class="did-meta">${when(d.at)} · <span data-did="${d.issue}">${
  esc(d.label)}</span></span></li>`).join('');
  return `<section class="did" aria-labelledby="did-h"><h2 id="did-h">What pg_sage did</h2>${
    h.stepped_back.map((text) => `<p class="note" data-stepped-back>${text}</p>`).join('')}${
    rows ? `<ul>${rows}</ul><p class="more"><a id="home-changes" href="#changes">All changes</a>
    </p>` : '<p class="empty">No changes yet. It read shop and found what is on this page.</p>'}
    </section>`;
}

function tilesHtml(h) {
  return `<section aria-labelledby="tiles-h"><h2 id="tiles-h">Health</h2><ul class="tiles">${
    h.tiles.map((t) => `<li class="tile tile-${t.state}" data-tile="${t.area}"><h3>
    <a id="tile-${slug(t.area)}" href="${t.href}">${t.area}</a></h3>
    <p class="tile-word"><span class="tile-icon">${icon(t.state)}</span>${t.word}</p>
    <p>${esc(t.text)}</p></li>`).join('')}</ul></section>`;
}

// titleOf: a finished incident is told in the past tense.
const isOverIncident = (id) => id === 'orders-stuck' && statusOf(id).key === 'fixed' && latest(id);
const titleOf = (id) => (isOverIncident(id)
  ? `orders was blocked for ${minutesSince(STUCK_SINCE, latest(id).at)}` : issueOf(id).title);

function issueRow(id) {
  const issue = issueOf(id);
  const s = statusOf(id);
  const back = ['later', 'never'].includes(s.key) ? btns([s.key === 'later'
    ? button('Bring it back', 'bringBack', id, issue.title)
    : button('Ask me again', 'bringBack', id, issue.title)], `row-${id}`) : '';
  return `<li class="row" data-row="${id}"><div><h3><a id="row-${id}" href="#issue/${id}">${
    esc(titleOf(id))}</a></h3><p>${
    esc(s.key === 'fixed' && latest(id) ? issue.resultText : issue.effect)}</p></div>
    <p class="row-side">${statusTag(id, s)}</p>${back}</li>`;
}

function issueGroup(title, ids, note = '') {
  if (!ids.length) return '';
  if (title === 'Solved') {
    return `<details id="solved" class="group" aria-label="Solved"><summary>Solved
    <span class="n">${
      ids.length}</span></summary><ul class="rows">${ids.map(issueRow).join('')}</ul></details>`;
  }
  return `<section class="group" aria-label="${title}"><h2>${title} <span class="n">${
    ids.length}</span></h2>${note ? `<p class="note">${note}</p>` : ''}
    <ul class="rows">${ids.map(issueRow).join('')}</ul></section>`;
}

function pageIssues() {
  const open = sortedCards().filter((id) => ['open', 'waiting'].includes(statusOf(id).key));
  const by = (u) => open.filter((id) => urgencyOf(id) === u);
  const n = open.length;
  return `<h1 tabindex="-1">Issues</h1><p class="lead">${n ? `${n} open ${n === 1 ? 'issue'
    : 'issues'} on shop, the most urgent first.`
    : `No open issues. pg_sage checked shop at ${clock(now())}.`}${S.reachable ? ''
    : ` This list is from ${since()}.`}</p>
    ${issueGroup('Act now', by('now'))}
    ${issueGroup('Plan', by('plan'), 'Not broken today. Each has a time frame.')}
    ${issueGroup('Tidy up', by('tidy'), 'Safe to leave for now.')}
    ${issueGroup('Being fixed', idsWith('working', 'checking'))}
    ${issueGroup('Set aside', idsWith('later', 'never'), 'pg_sage does not bring these up.')}
    ${issueGroup('Solved', idsWith('fixed'))}`;
}

const isKnown = (id) => S.issues.includes(id) || Boolean(latest(id) || S.closed[id]);

function pageIssue(id) {
  if (!isKnown(id)) return `<h1 tabindex="-1">This issue is not in shop</h1>
    <p class="lead">It may belong to another database, or it was solved more than 90 days ago.</p>
    ${btns([link('All issues', '#issues', '')], 'issue')}`;
  const issue = issueOf(id);
  const card = cardOf(id);
  const s = card.status;
  const open = ['open', 'waiting'].includes(s.key);
  return `<p class="crumb"><a id="crumb" href="#issues">All issues</a></p>
    <p class="meta">${open ? chip(card) : ''}${statusTag(id, s)}</p>
    <h1 tabindex="-1">${esc(titleOf(id))}</h1>${progress(id)}
    <p class="lead">${esc(open ? issue.effect : endText(id, s))}</p>
    <div class="issue"><div class="why">${whyHtml(id, issue, open)}</div>
    ${factsHtml(id, issue)}
    <div class="acts">${actsHtml(id, card, s)}</div>
    ${detailsHtml(id, issue)}</div>`;
}

function endText(id, s) {
  const c = latest(id);
  const { effect } = issueOf(id);
  if (!c) return s.key === 'fixed' ? `${s.text}.` : effect;
  if (c.undoing) return 'pg_sage is undoing this change.';
  if (c.runState === 'scheduled') return `pg_sage starts at 02:00. ${NOTHING_TO_DO}`;
  if (isLive(c)) return `${ISSUES[id].working}. ${NOTHING_TO_DO}`;
  if (c.resultState === 'undone') return 'You undid this change. shop is as it was before.';
  if (s.key === 'checking') return `${ISSUES[id].done}. ${issueOf(id).checking || CHECKS}`;
  if (isOverIncident(id)) return `It ended at ${clock(c.at)}. ${ISSUES[id].resultText}`;
  return s.key === 'fixed' ? `Fixed. ${ISSUES[id].resultText}` : effect;
}

const stepsHtml = (title, list) => `<h2>${title}</h2><ol class="steps">${
  list.map((t) => `<li>${esc(t)}</li>`).join('')}</ol>`;

// selfHtml: when pg_sage may not do it, a person can. The exact command stands under Details.
const isHeld = (id) => hasFix(id) && S.reachable && ['open', 'waiting'].includes(statusOf(id).key)
  && ['tell', 'refuse'].includes(decideIssue(id)[0]);
function selfHtml(id) {
  if (!isHeld(id)) return '';
  const last = id === 'orders-stuck' ? 'The sessions that wait then go on by themselves.'
    : 'pg_sage sees the change by itself and closes this issue.';
  return `${stepsHtml('How to do it yourself', ['Press Show the command.',
    'Run it in shop as the user postgres.', last])}
    ${btns([button('Show the command', 'showCommand', '', issueOf(id).title)], 'self')}`;
}

// answerHtml: the backup question again, with all four answers.
function answerHtml(id) {
  if (id !== 'shop-backup' || !backupUnknown()) return '';
  return `<fieldset class="choices ask-backup"><legend>Who makes backups of shop?</legend>${
    radios('backup', BACKUP_BY, S.form.backup || S.backup)}</fieldset>${
    S.form.error === 'backup' ? '<p class="error" id="form-error">Choose one answer first.</p>'
      : ''}${btns([button('Save', 'saveBackup', 'issue', 'who backs this up', 'main')], 'issue')}`;
}

function whyHtml(id, issue, open) {
  const steps = `${issue.steps && open ? stepsHtml('What to do', issue.steps) : ''}${
    sqlBlock('sql-command', 'Command', issue.command)}${open ? selfHtml(id) + answerHtml(id) : ''}`;
  const asks = !isHeld(id);
  const plan = issue.plan ? `<h2>${open && asks ? 'What pg_sage will do' :
    'What this change does'}</h2><p>${
    esc(issue.plan)}</p>` : '';
  const c = latest(id);
  const moving = c && c.runState !== 'cancelled' && c.resultState !== 'undone';
  const ignore = moving ? '' : `<h2>What happens if I ignore it</h2><p>${esc(issue.ignore)}</p>`;
  const agent = issue.who === 'developer' ? `<details id="agent-text"><summary>Text for my coding
    agent</summary>${sqlBlock('agent-copy-text', 'Text for a coding agent', AGENT_TEXT)}</details>`
    : '';
  return `${ignore}${steps}${plan}${agent}`;
}

function factsHtml(id, issue) {
  const c = latest(id);
  const asked = !c || c.runState === 'cancelled' || c.resultState === 'undone';
  const rows = [asked ? ['Time', issue.time] : ['Started', `${when(c.at)}, ${c.by === 'you'
    ? 'you said yes' : 'as you allowed'}`], ['Blocks your app?', issue.blocks],
    ['What can go wrong', RISKS[issue.kind]], ['Undo', issue.undo || issue.undoFact],
    ['How sure', issue.known],
    ['Good to know', issue.known ? '' : issue.sure]].filter(([, v]) => v);
  return `<dl class="facts">${rows.map(([k, v]) => `<div><dt>${k}</dt><dd>${esc(v)}</dd></div>`)
    .join('')}</dl>`;
}

// yesTo: while a yes is asked for, the index names and the exact statement stand open. A comment
// line, such as the command for the way back, stands only in Details.
const statement = (sql) => sql.split('\n').filter((t) => !t.startsWith('--')).join('\n');
const yesTo = (issue) => (issue.kind && issue.sql ? `${line('names', issue.names)}
  <pre class="yes-to">${esc(statement(issue.sql))}</pre>` : '');

function actsHtml(id, card, s) {
  if (['later', 'never'].includes(s.key)) {
    return btns([button(s.key === 'later' ? 'Bring it back' : 'Ask me again', 'bringBack', id,
      card.Title, 'main')], `issue-${id}`);
  }
  const own = `#issue/${id}`;
  const asking = id === 'shop-backup' && backupUnknown();
  const open = ['open', 'waiting'].includes(s.key);
  const list = card.Buttons.filter((b) => b.href !== own && !(asking && (b.href
    || b.act === 'answerBackup')));
  const reason = isHeld(id) || (hasFix(id) && !S.reachable && open)
    ? `<p class="reason">${esc(card.Sure)} ${esc(card.Todo)}</p>` : '';
  return `${reason}${open && hasFix(id) && decideIssue(id)[0] === 'ask' ? yesTo(issueOf(id)) : ''}${
    btns(open ? first(list) : list, `issue-${id}`)}`;
}

function detailsHtml(id, issue) {
  const c = latest(id);
  const kind = issue.kind || 'none';
  const run = c ? `<li>Change: ${c.runState} / ${c.resultState}, started ${when(c.at)}, by ${
    c.by === 'you' ? 'you' : 'pg_sage alone'}, as sage_agent.</li>` : '';
  const why = issue.kind ? `<li>Permission: ${S.level}. Decision: ${decideIssue(id)[0]}. ${
    reasonOf(decideIssue(id)[1])[0]}</li>` : '';
  const object = issue.object ? `<li>Object: ${issue.object}.</li>` : '';
  return `<details id="dba" class="dba" ${isHeld(id) ? 'open' : ''}>
    <summary>Details for a DBA</summary>
    ${sqlBlock('sql-run', issue.kind ? 'SQL of this fix' : 'SQL to check it', issue.sql)}
    ${sqlBlock('sql-undo', 'SQL of the undo', issue.undoSql)}
    <h4>Evidence</h4><ul class="evidence">${issue.evidence.map((e) => `<li>${esc(e)}</li>`)
    .join('')}</ul><h4>Record</h4><ul class="evidence"><li>Issue ${issue.cardId},
    kind ${kind}, database shop.</li>${object}${run}${why}</ul></details>`;
}

function changeRow(c) {
  const issue = ISSUES[c.issue];
  const n = S.changes.length - S.changes.indexOf(c);
  const result = c.runState === 'done' && !['checking', 'undone', 'none'].includes(c.resultState)
    && !c.undoing ? issue.resultText : '';
  const undoable = canUndo(c) && latest(c.issue) === c;
  const cancel = c.runState === 'scheduled'
    ? [button('Cancel', 'cancel', c.issue, issue.done)] : [];
  const by = c.by === 'you' ? 'You said yes' : 'pg_sage did it alone, as you allowed';
  const no = c.runState === 'done' && !issue.undoSql && !issue.nothingToUndo
    ? ` ${issueOf(c.issue).undo}` : '';
  return `<li class="row" data-change="${c.issue}"><div><h3><a id="change-${n}"
    href="#issue/${c.issue}">${esc(changeText(c))}</a></h3>
    <p>${by} · ${when(c.at)}</p>${result || no ? `<p>${esc(result)}${no}</p>` : ''}</div>
    <p class="row-side"><span class="status status-${isLive(c) ? 'working' : c.resultState}"
      data-change-label="${c.issue}">${esc(label(c))}</span></p>${
  btns([...(undoable ? [button('Undo', 'undo', c.issue, issue.done)] : []), ...cancel],
    `change-${n}`)}</li>`;
}

function pageChanges() {
  const waiting = sortedCards().filter((id) => statusOf(id).key === 'waiting');
  const live = S.changes.filter(isLive);
  const held = S.changes.filter((c) => c.runState === 'cancelled');
  const rest = S.changes.filter((c) => !isLive(c) && !held.includes(c));
  const aside = idsWith('later', 'never').length;
  const list = (title, rows, none = '') => (rows.length || none ? `<section class="group"
    aria-label="${title}"><h2>${title} <span class="n">${rows.length}</span></h2>${rows.length
    ? `<ul class="rows">${rows.map(changeRow).join('')}</ul>`
    : `<p class="empty">${none}</p>`}</section>` : '');
  return `<h1 tabindex="-1">Changes</h1><p class="lead">What pg_sage wants to change in shop, and
    what it has changed.</p>
    <section class="group" aria-label="Waiting for you"><h2>Waiting for you <span class="n">${
  waiting.length}</span></h2>${waiting.map((id) => cardHtml(cardOf(id), 'wait')).join('')
    || `<p class="empty">${noWaiting()}</p>${btns(noWaitingButtons(), 'none')}`}</section>
    ${list('Working', live)}${list('Did not run', held)}${list('Done', rest,
    'No changes yet. When pg_sage or you change something, it shows up here.')}
    ${aside ? `<p class="more"><a id="changes-aside" href="#issues">Set aside: ${aside}</a></p>`
    : ''}`;
}

function noWaiting() {
  if (S.stopped) return 'All changes are stopped.';
  if (!S.reachable) return 'pg_sage cannot change anything while it cannot reach shop.';
  if (S.level === 'watch') return 'Nothing waits for you. pg_sage only watches this database.';
  if (!S.access) return 'pg_sage needs access before it can ask.';
  return 'Nothing waits for you.';
}

function noWaitingButtons() {
  if (S.stopped || !S.reachable) return [];
  if (S.level === 'watch') return [link('Change permission', '#permission', '')];
  return S.access ? [] : [link('Give access', '#setup/2', '')];
}
