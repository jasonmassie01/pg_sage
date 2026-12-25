"""Steps several parts share. A step that today's dashboard does not offer goes by the API or psql
and says so, so that later checks still run."""
import re

from kit import APP_ROLE, PlaywrightError, Stuck

HOME, ISSUES, CHANGES = '/#/', '/#/issues', '/#/changes'
DID, AUTONOMY = '/#/ledger', '/#/autonomy'
# A button may say for a screen reader what it is about: "Do it: add one index on order_items".
_END = r'\W*(:|$)'
APPROVE = rf'^(do it|approve( and run)?|add the (missing )?index|run it|fix it){_END}'
UNDO = rf'^(undo( it)?|roll ?back( action)?|revert( action)?){_END}'
AGAIN = rf'^(do it|try again|run anyway){_END}'
CONFIRM = r'^(?!go back|cancel|keep|not now|close|no\b)\S'
MISSING_INDEX = 'order_items'
# Text a person can copy after opening every "details", "evidence" and "investigation" fold.
_OPEN_FOLDS = """() => { const m = document.querySelector('main') || document.body;
  m.querySelectorAll('details:not([open]) > summary').forEach(s => s.click());
  m.querySelectorAll('button[aria-expanded="false"]').forEach(b => {
    if (/investigation|detail|evidence|expand|the steps/i.test(
        b.innerText + (b.getAttribute('aria-label') || ''))) b.click() }) }"""
# The button that belongs to a subject: of all boxes that hold both, the smallest one wins.
_CARD_BUTTON = """([words, subject]) => {
  document.querySelectorAll('[data-journey]').forEach(e => e.removeAttribute('data-journey'));
  const W = new RegExp(words, 'i'), S = new RegExp(subject, 'i'), off = [];
  let best = null, size = 2500;
  for (const b of document.querySelectorAll('button, [role=button]')) {
    if (!b.offsetParent || !W.test(b.innerText.trim())) continue;
    let box = b.parentElement;
    while (box && box.innerText.length < size && !S.test(box.innerText)) box = box.parentElement;
    if (!box || box.innerText.length >= size) continue;
    if (b.disabled || b.ariaDisabled === 'true') { off.push(b.innerText); continue }
    best = b; size = box.innerText.length }
  if (best) best.setAttribute('data-journey', 'hit');
  return { label: best && best.innerText.trim().split('\\n')[0], off } }"""


_OWN_BOXES = """([subject, others]) => {
  const S = new RegExp(subject, 'i'), O = new RegExp(others, 'i'), boxes = new Set();
  for (const leaf of document.querySelectorAll('main *')) {
    if (leaf.children.length || !leaf.offsetParent || !S.test(leaf.innerText)) continue;
    // An individual change cannot inherit a label from the aggregate counts,
    // a neighbouring table row, or the next article on the page.
    let box = leaf.closest('tr, [role="row"], article, li');
    if (!box || !box.closest('main')) {
      box = leaf;
      while (box.parentElement.tagName !== 'MAIN' && !O.test(box.parentElement.innerText))
        box = box.parentElement;
    }
    boxes.add(box) }
  return [...boxes].map(b => b.innerText) }"""


def open_folds(person):
    for _ in range(2):
        person.page.evaluate(_OPEN_FOLDS)
        person.page.wait_for_timeout(700)


def read(person, route, folds=True):
    person.open(route, 2000)
    if folds:
        open_folds(person)
    return person.text()


def read_issues(person):
    """The list, and the page of each issue it links to (chapter 03: #/issue?...)."""
    text = [read(person, ISSUES)]
    links = person.page.evaluate("""[...new Set([...document.querySelectorAll('main a[href]')]
      .map(a => a.getAttribute('href')).filter(h => h.startsWith('#/issue?')))]""")
    return '\n'.join(text + [read(person, '/' + link) for link in links[:8]])


def own_text(person, subject, others):
    """Select one result row or card at a time, keeping unrelated summary counts out."""
    return '\n'.join(person.page.evaluate(_OWN_BOXES, [subject, others]))


def read_changes(person):
    """The Changes page with each of its lists opened."""
    text = [read(person, CHANGES)]
    tabs = person.page.get_by_role('tab', name=re.compile('waiting|in progress|history|done', re.I))
    for i in range(tabs.count()):
        tabs.nth(i).click()
        person.page.wait_for_timeout(1000)
        open_folds(person)
        text.append(person.text())
    return '\n'.join(text)


def card_button(person, words, subject, routes=(HOME, CHANGES, ISSUES)):
    """Leave the page open on the first enabled button for the subject; (label, notes)."""
    notes = []
    for route in routes:
        person.open(route, 1500)
        tabs = person.page.get_by_role('tab', name=re.compile('waiting|in progress|history', re.I))
        for i in range(-1, tabs.count() if route == CHANGES else 0):
            if i >= 0:
                tabs.nth(i).click()
                person.page.wait_for_timeout(900)
            hit = person.page.evaluate(_CARD_BUTTON, [words, subject])
            notes += [f'{route}: "{x.strip()}" is there but disabled' for x in hit['off']]
            if hit['label']:
                return hit['label'], notes
    return None, notes or ['no such button on ' + ', '.join(routes)]


def press(person):
    """Press the button card_button found, and confirm if asked. Returns what the page said."""
    person.page.locator('[data-journey=hit]').first.click()
    person.page.wait_for_timeout(1200)
    confirm(person)
    person.page.wait_for_timeout(1500)
    return person.text()[:300]


def confirm(person):
    box = person.page.locator('dialog[open], [role=dialog]:visible, [role=alertdialog]:visible')
    if box.count():
        reason = box.last.locator('[data-testid=confirm-dialog-reason]:visible')
        if reason.count():
            reason.fill("Review the result of this change on the test workload")
        phrase = box.last.locator('[data-testid=confirm-dialog-phrase]:visible')
        if phrase.count():
            phrase.fill(person.inst.db)
        buttons = box.last.locator('button:visible').filter(has_text=re.compile(CONFIRM, re.I))
        if buttons.count() and buttons.last.is_enabled():
            buttons.last.click()


def skip_setup(person):
    """Skip each remaining step of the setup wizard."""
    person.open(HOME, 1500)
    for _ in range(5):
        button = person.button(r'^skip')
        if not button:
            return
        try:
            button.click()
        except PlaywrightError:
            return  # the wizard closed itself after its last step
        person.page.wait_for_timeout(700)


def put_setting(person, key, value):
    _, now = person.api('GET', '/api/v1/config/global')
    generation = now.get('desired_generation', now.get('active_generation'))
    return person.api('PUT', '/api/v1/config/global',
                      {key: value, 'expected_generation': generation})


def ask_first_by_api(person):
    """Bind a change to the registration and version that the person reviewed."""
    path = f'/api/v1/databases/{person.inst.db}/permission'
    status, current = person.api('GET', path)
    if status != 200 or not current.get('registration_key') or not current.get('version'):
        raise Stuck(f'cannot read the permission for {person.inst.db}: {status}')
    status, body = person.api('PUT', path, {'level': 'ask', 'version': current['version'],
                                          'registration_key': current['registration_key']})
    if status != 200 or body.get('level') != 'ask':
        raise Stuck(f'cannot save Ask me first: {status}')
    return 'permission API: ask'


def grant_by_hand(inst):
    """What a DBA would type so that pg_sage may index order_items."""
    inst.sql('GRANT CREATE ON SCHEMA public TO sage_agent;'
             'ALTER TABLE public.order_items OWNER TO sage_agent')


def app_owns_tables(inst):
    """The usual small install: the shop's own role owns its tables. pg_sage has the right to
    end a session, which docs/quickstart.md does not give at first, so that a missing right
    cannot be the reason for a missing button."""
    inst.sql(''.join(f'ALTER TABLE public.{t} OWNER TO {APP_ROLE};' for t in
                     ('customers', 'orders', 'order_items', 'events', 'tickets'))
             + 'GRANT pg_signal_backend TO sage_agent')


def approve_by_api(person, timeout=170000):
    """POST /actions/execute, the only way to run a proposal today."""
    row = person.inst.sql("select id || '|' || recommended_sql from sage.findings "
                          "where category = 'missing_fk_index' order by id limit 1")
    if not row:
        raise Stuck('pg_sage has not found the missing index')
    finding, sql = row.split('|', 1)
    return person.api('POST', '/api/v1/actions/execute',
                      {'finding_id': int(finding), 'sql': sql}, timeout)


def order_id_indexes(inst):
    """[(name, valid)] of every index on order_items that starts with order_id."""
    rows = inst.sql("select i.indexrelid::regclass || '|' || i.indisvalid from pg_index i "
                    "join pg_attribute a on a.attrelid = i.indrelid and a.attnum = i.indkey[0] "
                    "where i.indrelid = 'public.order_items'::regclass "
                    "and a.attname = 'order_id' order by i.indexrelid")
    return [(r.split('|')[0], r.endswith('true')) for r in rows.splitlines()]


def describe(indexes):
    return ', '.join(f'{n} {"valid" if ok else "INVALID"}' for n, ok in indexes) or 'no index'
