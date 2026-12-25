"""Parts door (J-01..J-05) and ask (J-06, J-07): the first minutes."""
import re
import time

import judges
import steps
from checks import FAIL, NOT_POSSIBLE, PASS
from kit import MY_PASSWORD, browser, install, wait_for

BACKUP_ASK = r'who (backs|makes)|backed up\?|back(s)? (this|it) up|do you have (a )?backup'
BACKUP_ROUTES = ('/#/', '/#/setup?step=3', '/#/settings?section=backups', '/#/manage-databases',
                 '/#/database', '/#/facts', '/#/settings')
# An answer says who does it. "Not now", "Show the steps" or "Skip for now" is not an answer.
ANSWER = r'^(?!not now|skip|show|open|learn|i saved|i tested).*\b(host|provider|script|tool|we|i|me|nobody|yes)\b'
SAVE = r'^(apply|save)'
ASK_ROUTES = ('/#/', '/#/permission', '/#/setup?step=4', '/#/settings', '/#/manage-databases')
CHOSEN = """[...(document.querySelector('main') || document).querySelectorAll(
  'input:checked, [aria-checked=true], [aria-pressed=true]')]
  .map(e => (e.closest('label') || e).innerText)"""
BACKUP_KNOWN = re.compile(r'\b(host|provider|script|tool) (makes|backs)\b|you told us', re.I)
# Today's analyzer runs every 600 s. With --quick the wait ends at the promised 60 s.
CYCLE_SECONDS = 660


def door(note, quick):
    with install('door') as inst, browser(inst, signed_in=False) as p:
        sign_in(note, inst, p)
        found, waited = wait_for(lambda: len(judges.order(p.open(steps.ISSUES, 1500))) >= 3, 45, 3)
        issues = steps.read(p, steps.ISSUES)
        home = steps.read(p, steps.HOME)
        shot = p.shot('home')
        proof = [f'Issues listed {len(judges.order(issues))} of the planted facts '
                 f'after {waited} s (complete: {bool(found)})', f'screenshot {shot}',
                 f'top of Home: {judges.quote(home)}']
        for id_, (ok, seen) in (('J-02', judges.home_agrees(home, issues)),
                                ('J-03', judges.urgent_first(home, issues))):
            note.record(id_, PASS if ok else FAIL, seen, proof)
        pages = {'Home': home, 'Issues': steps.read_issues(p),
                 'Changes': steps.read_changes(p)}
        ok, seen = judges.one_twin(pages)
        lines = [judges.first_line(t, judges.DROP_TWIN) for t in pages.values()]
        note.record('J-04', PASS if ok else FAIL, seen, lines)
        backup_question(note, p)


def sign_in(note, inst, p):
    start = time.time()
    page = p.open('/')
    hint = judges.first_line(page, re.compile(r'\blogs?\b|first time|one-time', re.I))
    first = inst.first_password()
    p.first_sign_in()
    asked_again = bool(re.search(r'current password|new password', p.page.inner_text('body'), re.I))
    status, me = p.api('GET', '/api/v1/auth/me')
    home = p.open(steps.HOME, 2000) and p.page.inner_text('body')
    # A signed-in but empty or broken Home does not count: it must have
    # something to say (40 words) and name this database.
    shows = inst.db in home and len(p.text().split()) >= 40 and not p.button('^sign in')
    ok = not asked_again and status == 200 and first != MY_PASSWORD and shows
    note.record('J-01', PASS if ok else FAIL,
                ('' if shows else f'Home shows nothing about {inst.db}; ')
                + f'signed in {time.time() - start:.0f} s after opening the page; the '
                f'sign-in page {"says" if hint else "does not say"} where the first password is',
                [f'GET /auth/me: {status} {str(me)[:80]}', f'address: {p.page.url}',
                 f'Home names {inst.db}: {shows}', f'hint: {hint or "none"}'])


def backup_question(note, p):
    seen = []
    for route in BACKUP_ROUTES:
        text = p.open(route, 1500)
        line = judges.first_line(text, judges.SUBJECTS['backup'])
        seen.append(f'{route}: {line or "no word about backups"}')
        answer = give_answer(p, route)
        if answer:
            again = {r: p.open_again(r) for r in dict.fromkeys((steps.HOME, route))}
            asks = steps.card_button(p, ANSWER, BACKUP_ASK, (steps.HOME,))[0]
            shown = answer_shown(p)
            ok = bool(shown) and not asks
            seen += [f'after a reload {r}: {judges.first_line(t, judges.SUBJECTS["backup"])}'
                     for r, t in again.items()] + [f'the answer is shown as: {shown or "nothing"}']
            note.record('J-05', PASS if ok else FAIL, f'answered "{answer}" on {route}; after a '
                        f'reload it {"is remembered" if ok else "is not remembered"}', seen)
            return
    note.record('J-05', NOT_POSSIBLE, 'no page asks who backs this database up, so there is '
                'nothing to answer', seen)


def give_answer(p, route):
    """Say who does it: with a button on a card, or with a choice and Save. Returns the words."""
    select = backup_select(p)
    if select.count() == 1:
        select.select_option(label='My host does it')
        save = p.page.get_by_role('button', name='Save answer', exact=True)
        if save.count() != 1 or not save.is_enabled():
            return ''
        save.click()
        p.page.wait_for_timeout(1500)
        return 'My host does it'
    label, _ = steps.card_button(p, ANSWER, BACKUP_ASK, (route,))
    if label:
        steps.press(p)
        return label
    choices = p.page.get_by_role('radio', name=re.compile(ANSWER, re.I))
    if not re.search(BACKUP_ASK, p.text(), re.I) or not choices.count():
        return ''
    choices.first.check()
    label = p.page.evaluate(CHOSEN)[0].split('\n')[0]
    save = p.button(SAVE)
    if save:
        save.click()
        p.page.wait_for_timeout(1500)
    return label


def backup_select(p):
    return p.page.get_by_role('combobox', name=re.compile(r'^Who makes the backups', re.I))


def answer_shown(p):
    """The stored answer after a reload: a checked choice, or a line that says who makes them."""
    for route in BACKUP_ROUTES[:3]:
        text = p.open_again(route)
        select = backup_select(p)
        if select.count() == 1 and select.input_value() == 'host':
            return f'{route}: My host does it'
        chosen = [c for c in p.page.evaluate(CHOSEN) if re.search(ANSWER, c, re.I)]
        if re.search(BACKUP_ASK, text, re.I) and chosen:
            return f'{route}: {chosen[0].splitlines()[0]}'
        line = judges.first_line(text, BACKUP_KNOWN)
        if line:
            return f'{route}: {line}'
    return ''


def ask(note, quick):
    with install('ask') as inst, browser(inst) as p:
        steps.grant_by_hand(inst)  # so that only the permission can keep it from asking
        how = choose_ask_first(note, p)
        waits_for_me(note, inst, p, how, 60 if quick else CYCLE_SECONDS)


def choose_ask_first(note, p):
    """Watch only first, then Ask me first: it is the default of the spec, so without the way
    there and back a page that saves nothing would pass."""
    _, away = pick(p, 'Watch only')
    before = level(p)
    route, proof = pick(p, 'Ask me first')
    if not route:
        note.record('J-06', NOT_POSSIBLE, 'no page offers "Ask me first"', bypass='API')
        return steps.ask_first_by_api(p)
    now = level(p)
    p.open_again(steps.HOME)
    after = p.page.inner_text('body')
    chosen = ' '.join(p.page.evaluate(CHOSEN))
    # The setup step lists all three positions; then only the chosen one counts.
    shown = 'Ask me first' in (chosen if 'Do safe things' in after else after)
    proof += [f'"Watch only" before it: {away[0] if away else "no page offers it"}',
              f'GET permission: {before}, then {now}',
              f'Home shows it as chosen after a reload: {shown}']
    if (before, now) == ('watch', 'ask') and shown:
        note.record('J-06', PASS, 'saved, and shown after a reload', proof)
        return 'dashboard'
    how = steps.ask_first_by_api(p)
    note.record('J-06', FAIL, f'the choice is offered but not saved: {proof[0]}', proof,
                bypass=how)
    return how


def level(p):
    status, body = p.api('GET', f'/api/v1/databases/{p.inst.db}/permission')
    return body.get('level') if status == 200 and isinstance(body, dict) else status


def pick(p, words):
    """Choose one of the three positions and save it. Returns (route, what the page said)."""
    for route in ASK_ROUTES:
        p.open(route, 1500)
        step = p.button('how much may (i|pg_sage) do')
        if step:
            step.click()
            p.page.wait_for_timeout(1000)
        choice = p.page.get_by_role('radio', name=re.compile(words, re.I))
        if choice.count():
            break
    else:
        return '', []
    choice.first.check()
    p.page.wait_for_timeout(900)
    refusal = judges.first_line(p.text(), re.compile('cannot change it|refused', re.I))
    save = p.button(r'^Save permission$') or p.button(SAVE)
    if save:
        save.click()
        p.page.wait_for_timeout(1500)
    return route, [refusal or ('saved' if save else 'no way to save it'),
                   f'{route}: button to save: {bool(save)}']


def waits_for_me(note, inst, p, how, limit):
    start = time.time()

    def look():
        asked = time.time() - start  # reading two pages takes seconds that are not pg_sage's
        label, _ = steps.card_button(p, steps.APPROVE, steps.MISSING_INDEX,
                                     (steps.HOME, steps.CHANGES))
        return label and (label, asked)
    hit, waited = wait_for(look, limit, 5)
    queue = inst.sql("select count(*) from information_schema.tables where table_schema='sage' "
                     "and table_name='action_queue'") == '1'
    rows = inst.sql('select count(*) from sage.action_queue') if queue else 'no such table'
    why = why_silent(inst)
    proof = [f'permission set by: {how}', f'rows in sage.action_queue: {rows}', f'reason: {why}']
    if hit:
        note.record('J-07', PASS if hit[1] <= 60 else FAIL,
                    f'waiting with the button "{hit[0]}" after {hit[1]:.0f} s', proof)
        return
    note.record('J-07', FAIL, f'nothing waited for an answer in {waited:.0f} s '
                f'({"more than one" if waited >= 610 else "no full"} analysis cycle); the stored '
                f'reason is {why}', proof)


def why_silent(inst):
    """What pg_sage wrote down about the missing index instead of asking."""
    if not inst.sql("select 1 from information_schema.tables where table_schema = 'sage' "
                    "and table_name = 'decision'"):
        return 'not recorded'
    return inst.sql("select string_agg(distinct verdict || ' / ' || reason, ', ') "
                    "from sage.decision where target_objects::text || intent "
                    "ilike '%order_items%'") or 'not recorded'
