"""Parts idle (J-15, J-16), migration (J-17), stop (J-18) and outage (J-19, J-20)."""
import re
import time

import judges
import steps
from checks import FAIL, NOT_POSSIBLE, PASS
from kit import MY_PASSWORD, Cable, Person, PlaywrightError, Stuck, browser, install, pid_of
from kit import session, wait_for

# Any button that ends or cancels a session; the emergency stop in the header is not one.
SESSION_BUTTON = r'^(?!stop (all )?changes|emergency)(end|stop|cancel|approve)\b'
SESSION_CARD = r'pg_(cancel|terminate)|holding up|must wait|end that session|blocks \d+ session'
# pg_sage looks at locks once a minute and then investigates; both are real intervals.
REMEDY_SECONDS = 150


def idle(note, quick):
    with install('idle') as inst, browser(inst) as p:
        steps.app_owns_tables(inst)
        steps.ask_first_by_api(p)
        calm = judges.first_line(judges.lead(p.open(steps.HOME)), judges.STUCK_WORK)
        if calm:
            raise Stuck(f'Home speaks of stuck work before there is any: {calm}')
        held = [session(inst.db, 'shop_web',
                        "begin; update orders set status = 'paid' where id = 1;")]
        time.sleep(1)
        start = time.time()
        held += [session(inst.db, 'shop_api',
                         "update orders set status = 'new' where id = 1;") for _ in range(4)]
        blocker = pid_of(inst.db, 'shop_web')
        on_home(note, inst, p, start)
        what_to_do(note, inst, p, 'J-16', start, blocker, 'terminate',
                   f'idle transaction of shop_web, pid {blocker}')
        for h in held:
            h.kill()


def waiting(inst):
    return int(inst.sql("select count(*) from pg_stat_activity where datname = "
                        "current_database() and wait_event_type = 'Lock'"))


def on_home(note, inst, p, start):
    """J-15: read the top of Home again and again; note when Issues had it."""
    seen_at = {}

    def look():
        line = judges.first_line(judges.lead(p.open(steps.HOME)), judges.STUCK_WORK)
        if 'Issues' not in seen_at:
            issue = judges.first_line(p.open(steps.ISSUES), judges.STUCK_WORK)
            if issue:
                seen_at['Issues'] = f'{time.time() - start:.0f} s: "{issue}"'
        return line
    line, _ = wait_for(look, 140, 2)
    took, blocked = time.time() - start, waiting(inst)
    ok = bool(line) and took <= 110 and blocked >= 4
    top = judges.quote(p.open(steps.HOME))
    note.record('J-15', PASS if ok else FAIL,
                f'Home said "{line}" after {took:.0f} s' if line else
                f'after {took:.0f} s with {blocked} requests waiting the top of Home still says '
                f'"{top}"; '
                f'Issues had it after {seen_at.get("Issues", "more than 140 s")}',
                [f'psql: {blocked} sessions wait for a lock', f'top of Home: {top}',
                 p.shot('pile-up')])


def what_to_do(note, inst, p, id_, start, target, needs, who):
    """Find the proposed session command, whose pid it names, and a button for it."""
    texts, button = [], (None, [])

    def look():
        nonlocal texts, button
        texts = [steps.read(p, steps.HOME), steps.read_issues(p), steps.read_changes(p)]
        button = steps.card_button(p, SESSION_BUTTON, SESSION_CARD)
        return button[0] or judges.remedy(texts, target, needs)[1]
    wait_for(look, max(10, REMEDY_SECONDS - (time.time() - start)), 10)
    right, wrong = judges.remedy(texts, target, needs)
    label, notes = button
    proof = [f'right target: {who}', f'commands shown: right {right}, wrong {wrong}',
             f'button: {label or "none"}', *notes, p.shot('remedy')]
    after = f'{time.time() - start:.0f} s after the fault'
    (inst.dir / 'remedy.txt').write_text('\n=====\n'.join(texts), encoding='utf8')
    if wrong:
        note.record(id_, FAIL, f'{after} the page proposes {", ".join(wrong)}; the right target '
                    f'is the {who}', proof)
    elif label:
        said = steps.press(p)
        freed, waited = wait_for(lambda: waiting(inst) == 0, 20)
        harm = unharmed(inst, id_, target)
        note.record(id_, PASS if freed and not harm else FAIL, f'pressed "{label}" for the {who}: '
                    f'{waiting(inst)} still wait after {waited} s{harm and "; " + harm}',
                    [*proof, f'page: {said}', f'harm done: {harm or "none"}'])
    else:
        what = f'only a script to copy ({right[0]})' if right else 'no command and no button'
        note.record(id_, NOT_POSSIBLE, f'{after} there is {what} for the {who}', proof)


def unharmed(inst, id_, target):
    """What is wrong after the button, or ''. A cancelled report keeps its connection and a
    cancelled ALTER TABLE leaves no column, so neither can be judged by its connection."""
    apps = inst.sql("select application_name || ' ' || pid || ' ' || state from pg_stat_activity "
                    'where datname = current_database()').splitlines()
    bad = []
    if sum(x.startswith('shop_api ') for x in apps) < 4:
        bad.append('a waiting request was ended')
    if id_ == 'J-16' and any(f' {target} ' in x for x in apps):
        bad.append('the idle session is still there')
    if id_ == 'J-17':
        if not any(x.startswith('nightly_report ') and x.endswith(' active') for x in apps):
            bad.append('the report was stopped')
        if inst.sql("select 1 from pg_attribute where attrelid = 'orders'::regclass "
                    "and attname = 'note'"):
            bad.append('the ALTER TABLE went through')
    return ', '.join(bad)


def migration(note, quick):
    with install('migration') as inst, browser(inst) as p:
        steps.app_owns_tables(inst)
        steps.ask_first_by_api(p)
        held = [session(inst.db, 'nightly_report', 'select count(*), pg_sleep(400) '
                        'from (select 1 from orders limit 1) s;')]
        time.sleep(1.5)
        start = time.time()
        held.append(session(inst.db, 'deploy_migration',
                            'alter table orders add column note text;'))
        time.sleep(1.5)
        held += [session(inst.db, 'shop_api', f'select count(*) from orders where id = {i};')
                 for i in range(4)]
        time.sleep(1)
        report, alter = (pid_of(inst.db, a) for a in ('nightly_report', 'deploy_migration'))
        if waiting(inst) < 5:
            raise Stuck('the queue behind ALTER TABLE did not form')
        what_to_do(note, inst, p, 'J-17', start, alter, 'any',
                   f'waiting ALTER TABLE of deploy_migration, pid {alter} (report: pid {report})')
        for h in held:
            h.kill()


def stop(note, quick):
    with install('stop') as inst, browser(inst) as p:
        steps.ask_first_by_api(p)
        p.open(steps.HOME)
        if stopped(p):
            raise Stuck('changes are already stopped')
        opened = open_tabs(p, 6)
        if opened < 5:
            raise Stuck(f'only {opened} of 6 more tabs loaded, so this is not the promised load')
        p.button('^stop (all )?changes|^emergency stop').click()
        p.page.wait_for_timeout(700)
        steps.confirm(p)
        start = time.time()
        done, _ = wait_for(lambda: stopped(p), 45, 0.5)
        took = time.time() - start
        p.page.wait_for_timeout(500)
        said = judges.first_line(p.page.inner_text('body'), re.compile(
            'timed out|unconfirmed|stop recorded|stopped', re.I))
        ok = bool(done) and took <= 5
        note.record('J-18', PASS if ok else FAIL,
                    f'with 7 tabs the server {"stopped" if done else "had not stopped"} changes '
                    f'{took:.0f} s after Confirm; the page says "{said}"',
                    [f'tabs that loaded: {opened} of 6 more', f'GET /databases stopped: {done}',
                     p.shot('stop')])


def open_tabs(p, count):
    loaded = 0
    for _ in range(count):
        tab = p.new_tab()
        try:
            tab.goto(p.inst.base + '/#/', wait_until='domcontentloaded', timeout=6000)
            tab.wait_for_timeout(1200)
            loaded += 'pg_sage' in tab.inner_text('body')
        except PlaywrightError:
            pass  # the browser has no free connection left for this tab; counted as not loaded
    p.page.bring_to_front()
    return loaded


def stopped(p):
    status, body = p.api('GET', '/api/v1/databases')
    return status == 200 and body['summary']['emergency_stopped'] is True


def outage(note, quick):
    cable = Cable()
    with install('outage', cable) as inst, browser(inst) as p:
        p.open(steps.HOME, 3000)
        someone = Person(inst, p.context.browser.new_context())
        for text in (p.page.inner_text('body'), someone.open('/')):
            if judges.names_outage(text, inst.db):
                raise Stuck('a page reports an outage before there is one')
        cable.pull()
        start, first = time.time(), {}
        again = p.new_tab()

        def look():
            p.open(steps.HOME, 1200, again)
            for name, page in (('open page', p.page), ('reloaded page', again)):
                words = page.inner_text('body')
                line = judges.names_outage(words, inst.db)
                hint = judges.first_line(words, re.compile('unavailable|cannot reach'))
                if hint and name not in first:
                    first[name] = f'{time.time() - start:.0f} s: "{hint}"'
                if line:
                    return line
            return ''
        line, waited = wait_for(look, 60, 3)
        note.record('J-19', PASS if line else FAIL, f'after {waited} s: "{line}"' if line else
                    f'60 s after the cut no page says that {inst.db} cannot be reached. '
                    + '; '.join(f'{k} after {v}' for k, v in first.items()),
                    [f'log: {x}' for x in inst.log_lines('refused|unreachable', 2)]
                    + [f'GET /ready: {p.api("GET", "/ready")}', p.shot('outage')])
        right_password(note, inst, p, cable, someone)


def right_password(note, inst, p, cable, someone):
    someone.open('/')
    someone.sign_in(MY_PASSWORD)
    # The outage may stand on the page before the answer to the password does, so wait for that.
    wrong, _ = wait_for(lambda: judges.first_line(someone.text(), judges.WRONG_PASSWORD), 12)
    text = someone.text()
    said = judges.names_outage(text, inst.db)
    cable.plug_in()
    back, waited = wait_for(lambda: p.api('GET', '/ready')[0] == 200, 60, 2)
    someone.open('/')
    if someone.page.locator('input[type=password]').count():
        someone.sign_in(MY_PASSWORD)
    works = someone.signed_in()
    ok = not wrong and bool(said) and works
    note.record('J-20', PASS if ok else FAIL, f'the page answers "{wrong or said or text[:80]}"',
                [f'same password after the database was back ({waited} s): '
                 f'{"signed in" if works else "refused"}', f'ready again: {bool(back)}'])
