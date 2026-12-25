// ui.js: small HTML helpers and the frame around every page.
const esc = (s) => String(s).replace(/[&<>"]/g,
  (ch) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;' }[ch]));
const slug = (s) => String(s).toLowerCase().replace(/[^a-z0-9]+/g, '-');
const about = (text) => (text ? `<span class="sr">: ${esc(text)}</span>` : '');

const ICONS = {
  ok: '<path d="M5 12.5l4.5 4.5L19 7.5"/>',
  plan: '<rect x="4" y="5.5" width="16" height="14.5" rx="2"/>'
    + '<path d="M4 10h16M8.5 3v4M15.5 3v4"/>',
  now: '<path d="M12 6v7.5M12 17.6v.4"/>',
  unknown: '<path d="M8.8 9a3.3 3.3 0 1 1 4.7 3c-1 .5-1.5 1.1-1.5 2.2M12 17.8v.3"/>',
};
function icon(name) {
  return `<svg viewBox="0 0 24 24" aria-hidden="true" focusable="false">${ICONS[name]}</svg>`;
}

// btn: the visible words come first in the accessible name, then what it is about.
function btn(b, scope) {
  const id = `${scope}-${slug(b.text)}`;
  const cls = `btn ${b.style || ''}`;
  if (b.href) return `<a id="${id}" class="${cls}" href="${b.href}">${b.text}${about(b.about)}</a>`;
  return `<button type="button" id="${id}" class="${cls}" data-act="${b.act}"
    data-arg="${esc(b.arg || '')}">${b.text}${about(b.about)}</button>`;
}
const btns = (list, scope) => (list.length
  ? `<div class="btns">${list.map((b) => btn(b, scope)).join('')}</div>` : '');

function chip(card) {
  const text = URGENCY[card.Urgency] + (card.Horizon ? ` ${card.Horizon}` : '');
  return `<span class="chip chip-${card.Urgency}">${text}</span>`;
}
const statusTag = (id, s) => `<span class="status status-${s.tone || s.key}" data-status="${id}">${
  esc(s.text)}</span>`;

const line = (cls, text) => (text ? `<p class="${cls}">${esc(text)}</p>` : '');
function cardHtml(card, scope = 'card') {
  const done = card.Kind === 'change';
  const title = ISSUES[card.ID] ? `<a href="#issue/${card.ID}">${esc(card.Title)}</a>`
    : esc(card.Title);
  return `<article class="card card-${card.Kind}" data-card="${card.ID}"
      aria-labelledby="${scope}-${card.ID}">
    <div class="card-head"><p class="meta">${done || card.ID === 'offer' ? '' : chip(card)}${
  statusTag(card.ID, card.status)}</p>
    <h3 id="${scope}-${card.ID}" tabindex="-1">${title}</h3></div>
    ${line('effect', card.Effect)}${line('doing', card.Doing)}
    <p class="todo"><strong>${esc(card.Todo)}</strong>${
  card.Undo ? ` <span class="undo">${esc(card.Undo)}</span>` : ''}</p>
    ${line('sure', card.Sure)}${line('names', card.Names)}
    ${btns(card.Buttons, `${scope}-${card.ID}`)}</article>`;
}

function sqlBlock(id, title, sql) {
  if (!sql) return '';
  return `<div class="sql"><div class="sql-head"><h4 id="${id}-h">${title}</h4>
    <button type="button" class="btn small" id="${id}-copy" data-act="copy" data-arg="${id}">Copy${
  about(title)}</button></div>
    <pre id="${id}" tabindex="0" role="region" aria-labelledby="${id}-h">${esc(sql)}</pre></div>`;
}

const NAV = [['home', 'Home'], ['issues', 'Issues'], ['changes', 'Changes'], ['ask', 'Ask'],
  ['databases', 'Databases'], ['settings', 'Settings']];
// navOpen: a person opened Advanced. On a page of the group it is open in any case.
let navOpen = false;
const NAV_FOR = { issue: 'issues', permission: 'settings', setup: 'settings' };

function navHtml(page) {
  const { issues, waiting } = getHome().counts;
  const counts = { issues: [issues, 'open'], changes: [waiting, 'waiting for you'] };
  const current = NAV_FOR[page] || page;
  const item = ([key, text]) => {
    const [n, word] = counts[key] || [0];
    return `<li><a id="nav-${key}" href="#${key}" ${current === key ? 'aria-current="page"' : ''}>
      ${text}${n ? `<span class="count" data-count="${key}">${n}<span class="sr"> ${word}</span>
      </span>` : ''}</a></li>`;
  };
  const inAdvanced = ADVANCED.some(([k]) => location.hash === `#advanced/${k}`);
  return `<nav id="nav" aria-label="Main"><ul>${NAV.map(item).join('')}</ul>
    <details id="nav-advanced" ${inAdvanced || navOpen ? 'open' : ''}><summary>Advanced</summary>
    <ul>${ADVANCED.map(([k, t]) => `<li><a id="nav-adv-${k}" href="#advanced/${k}" ${
  location.hash === `#advanced/${k}` ? 'aria-current="page"' : ''}>${t}</a></li>`).join('')}
    </ul></details></nav>`;
}

const BRAND = `<a id="brand" class="brand" href="#home">
  <span class="mark" aria-hidden="true">pg<i>_</i>
  </span><span>pg_sage</span></a>`;

function topHtml(home) {
  const stop = S.stopped
    ? btn(button('Resume changes', 'allowAll', '', 'on shop'), 'top')
    : btn(button('Stop all changes', 'confirmStopAll', '', 'on shop', 'danger'), 'top');
  return `<header class="top"><p class="where"><a id="top-db" href="#databases">shop</a>
      <span${S.reachable ? '' : ' class="old"'}>${S.reachable ? `Checked ${home.as_of}`
    : `Last answer ${home.as_of}`}</span></p>
    <p class="may">Permission: <a id="top-permission" href="#permission">${
  PERMISSIONS[S.level][0]}</a></p>${stop}</header>`;
}

const ACCOUNT_ROW = '<p class="account"><a id="nav-account" href="#advanced/account">'
  + 'you@example.com</a> <a id="nav-sign-out" href="#advanced/sign-out">Sign out</a></p>';

function activeIncident() {
  return S.issues.find(isNow);
}

function bannerHtml(home, page, arg) {
  const { stopped: hold, banner } = home;
  const stopped = hold ? `<div class="banner banner-hold"><p><strong>All changes are stopped.
    </strong> You stopped them at ${clock(hold.at)}. pg_sage still watches shop. Undo still
    works.</p></div>` : '';
  if (!banner || page === 'home') return stopped;
  const id = banner.issue_id;
  const go = page === 'issue' && arg === id ? ''
    : btn(link('See what to do', `#issue/${id}`, banner.title), 'banner');
  return `${stopped}<div class="banner banner-now" data-incident="${id}"><p><strong>Act now
    </strong> ${esc(banner.title)}. Since ${banner.since}.</p>${go}</div>`;
}

function frame(page, arg, body) {
  const home = getHome();
  return `<a id="skip" class="skip" href="#main">Skip to the page</a>
    <div class="shell"><div class="side">${BRAND}
      <button type="button" id="menu" class="btn" data-act="menu" aria-expanded="${S.menu
    ? 'true' : 'false'}" aria-controls="side-body">Menu</button>
      <div id="side-body" class="${S.menu ? 'open' : ''}">${navHtml(page)}${ACCOUNT_ROW}</div></div>
    <div class="body">${topHtml(home)}${bannerHtml(home, page, arg)}
      <main id="main" class="page page-${page}">${body}</main></div></div>`;
}

function progress(id) {
  const c = latest(id);
  if (!c || c.runState === 'cancelled') return '';
  const undone = c.undoing || c.resultState === 'undone';
  const steps = ['Waiting for you', 'Working', 'Done, checking that it helps', 'Result'];
  let at = { scheduled: 0, running: 1 }[c.runState];
  if (at === undefined) at = c.resultState === 'checking' ? 2 : 3;
  if (at === 3 && !undone) steps[3] = label(c);
  if (undone) steps.splice(2, 2, 'Done', c.undoing ? 'Undoing' : 'Undone');
  if (c.by === 'pg_sage') steps[0] = 'Allowed by you';
  if (c.runState === 'scheduled') steps[0] = 'Scheduled for 02:00';
  return `<ol class="progress" aria-label="Progress of this change">${steps.map((s, i) => `<li ${
    i === (undone ? 3 : at) ? 'aria-current="step"' : ''} class="${i <= (undone ? 3 : at)
    ? 'past' : ''}">${s}</li>`).join('')}</ol>`;
}
