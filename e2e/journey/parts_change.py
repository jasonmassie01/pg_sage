"""Parts privilege (J-08), change (J-09, J-12..J-14), build (J-10, J-11): one index, ask to undo."""
import re
import threading
import time

import judges
import steps
from checks import FAIL, NOT_POSSIBLE, PASS
from kit import Stuck, browser, install, psql, session, wait_for

ORDER_ID = 'order_items'
OFFER = re.compile(r'CREATE INDEX [^;]*order_items|order_items[^.\n]*has no index|public\.'
                   r'order_items\(order_id\)|deleting (an order|from orders) (is slow|reads)', re.I)
CHANGE = r'order_items|\badd(ed)? an index'
OTHER_ISSUES = (r'idx_orders_status|tickets|duplicate|same index|id counter|backup|archiving'
                r'|clean(ed)? ?up|refreshed|fresh picture|customers|events')
# Statements a grant script may hold. Anything else on the page is not run by this test.
GRANTING = re.compile(r'(GRANT|ALTER (TABLE|SCHEMA|SEQUENCE|VIEW) \S+ OWNER|REASSIGN OWNED'
                      r'|CREATE ROLE|SET LOCAL (lock|statement)_timeout)\b', re.I)
FRAME = re.compile(r'^\s*(BEGIN|START TRANSACTION|COMMIT)\s*;\s*$', re.I | re.M)
DO_BLOCK = re.compile(r'\bDO\s+\$(\w*)\$(.*?)\$\1\$\s*;', re.I | re.S)
NOT_A_GRANT = re.compile(r'\b(ALTER|COPY|CREATE|DELETE|DROP|EXECUTE|INSERT|TRUNCATE|UPDATE)\b',
                         re.I)
NO_ADMIN = """DO $$ BEGIN IF EXISTS (SELECT FROM pg_roles r WHERE r.rolsuper
  AND pg_has_role('sage_agent', r.oid, 'MEMBER')) THEN
  RAISE EXCEPTION 'the script makes sage_agent an administrator'; END IF; END $$;"""
PROBE = 'SET LOCAL ROLE sage_agent; CREATE INDEX jr_probe ON public.order_items (order_id);'
CODE = "[...document.querySelectorAll('pre, code, textarea')].map(e => e.innerText || e.value)"
LOCK_SECONDS = 40
BUILDING = r"""select pid, leader_pid, query_start from pg_stat_activity
  where datname = current_database() and usename = 'sage_agent' and state = 'active'
  and regexp_replace(query, '/\*.*?\*/', '', 'g') ~* '^\s*create\s+(unique\s+)?index'"""


def change(note, quick):
    with install('change') as inst, browser(inst) as p:
        steps.grant_by_hand(inst)
        how = steps.ask_first_by_api(p)
        before, _ = wait_for(lambda: offers(p), 40, 3)
        built = approve_index(note, inst, p, how)
        done = time.time()
        if not built:
            return  # the four checks below need a finished change: NOT RUN
        p.page.wait_for_timeout(15000)
        ok, seen = judges.result_words({name: own_words(p, route) for name, route in (
            ('Home', steps.HOME), ('Changes', steps.CHANGES), ('Issues', steps.ISSUES),
            ('What pg_sage did', steps.DID))})
        note.record('J-12', PASS if ok else FAIL, seen,
                    [f'psql: {steps.describe(steps.order_id_indexes(inst))}', p.shot('result')])
        p.page.wait_for_timeout(max(0, int(60 - (time.time() - done)) * 1000))
        still_offered(note, inst, p, before)
        undo(note, inst, p)


def privilege(note, quick):
    with install('privilege') as inst, browser(inst) as p:
        steps.skip_setup(p)
        early = offered_scripts(p)  # before a permission is chosen today shows "Grant more" here
        steps.ask_first_by_api(p)
        try:
            said = f'pressing on without it: {steps.approve_by_api(p)}'
        except Stuck as e:
            said = str(e)
        blocks = early + offered_scripts(p)
        if not any(outcome(inst, b)[0] for b in blocks):
            p.page.wait_for_timeout(45000)  # the page gets the promised minute to offer more
            blocks += offered_scripts(p)
        try_scripts(note, inst, blocks, said)


def is_grant_script(block):
    """Only roles, grants and owners. No other script on a page is run by this test."""
    code = FRAME.sub('', re.sub(r'--.*', '', block))
    if any(NOT_A_GRANT.search(m[2]) for m in DO_BLOCK.finditer(code)):
        return False
    statements = [s.strip() for s in DO_BLOCK.sub('', code).split(';') if s.strip()]
    return bool(statements) and all(GRANTING.match(s) for s in statements)


def outcome(inst, block):
    """(works, error) of one script, run for real as the administrator and rolled back, because
    roles are shared by the whole server. Its own BEGIN and COMMIT are left out for that."""
    script = FRAME.sub('', block)
    end = '' if script.rstrip().endswith(';') or '--' in script else ';'
    code, _, error = psql(inst.db, f'BEGIN;\n{script}{end}\n{NO_ADMIN}\n{PROBE}\nROLLBACK;',
                          check=False)
    return code == 0, error.split('ERROR:')[-1].strip().split('\n')[0]


def offered_scripts(p):
    """Every grant script a person could copy from the pages where one may be."""
    blocks = []
    for route in (steps.HOME, '/#/setup?step=2', steps.CHANGES, steps.ISSUES, steps.AUTONOMY):
        steps.read(p, route)
        grant = p.page.locator('button:visible').filter(has_text=re.compile('^Grant more$'))
        if grant.count():
            grant.last.click()
            p.page.wait_for_timeout(2000)
        blocks += [b.strip() for b in p.page.evaluate(CODE) if is_grant_script(b)]
    return blocks


def try_scripts(note, inst, blocks, said):
    """J-08: one of the offered scripts, copied alone, must be enough."""
    works, before = outcome(inst, '')
    blocks = list(dict.fromkeys(blocks))
    each = {b: outcome(inst, b) for b in blocks}
    together = outcome(inst, '\n'.join(b if '--' in b else b.rstrip(';') + ';' for b in blocks))
    proof = [f'without a script: {before}', said, f'{len(blocks)} scripts offered: '
             + ' | '.join(' '.join(b.split())[:90] for b in blocks),
             f'all of them together: {together[1] or "the index can be built"}']
    if works:
        raise Stuck('pg_sage could build the index before any script; nothing to test')
    if not blocks:
        note.record('J-08', NOT_POSSIBLE, 'no page offers a script', proof)
        return
    good = next((b for b, (ok, _) in each.items() if ok), '')
    note.record('J-08', PASS if good else FAIL, 'one script is enough' if good else
                f'none of the {len(blocks)} scripts the pages offer is enough, '
                + ('only all of them together' if together[0] else
                   f'and all together neither: {together[1]}'),
                proof + ([f'the script: {good}'] if good else []))


def find_button(p, words=steps.APPROVE):
    """Ask means ask within a minute, so a button gets a minute to appear."""
    notes = []

    def look():
        label, notes[:] = steps.card_button(p, words, ORDER_ID)
        return label
    return wait_for(look, 60, 4)[0], notes


def approve_index(note, inst, p, how):
    label, notes = find_button(p)
    if label:
        said = steps.press(p)
        good, waited = wait_for(lambda: has_valid(inst), 60, 2)
        state = steps.describe(steps.order_id_indexes(inst))
        note.record('J-09', PASS if good else FAIL, f'pressed "{label}": {state} after {waited} s',
                    [f'psql: {state}', f'page: {said}'])
        return good
    status, body = steps.approve_by_api(p)
    indexes = steps.order_id_indexes(inst)
    note.record('J-09', NOT_POSSIBLE, 'no page has a button that runs it; by the API: '
                f'{status}, {steps.describe(indexes)}', notes + [str(body), f'permission: {how}'],
                bypass='POST /api/v1/actions/execute')
    return any(ok for _, ok in indexes)


def has_valid(inst):
    return any(ok for _, ok in steps.order_id_indexes(inst))


def own_words(p, route):
    """What one page says about this change and nothing else on it."""
    if route == steps.CHANGES:
        texts = []
        steps.read(p, route)
        for name in (None, 'in progress', 'history|done'):
            tab = p.page.get_by_role('tab', name=re.compile(name or '^$', re.I))
            if tab.count():
                tab.first.click()
                p.page.wait_for_timeout(1000)
                steps.open_folds(p)
            texts.append(steps.own_text(p, CHANGE, OTHER_ISSUES))
        return '\n'.join(texts)
    steps.read(p, route)
    return steps.own_text(p, CHANGE, OTHER_ISSUES)


def offers(p):
    """{page: line} of every page that asks for this index, without what is fixed already."""
    found = {}
    for name, route in (('Home', steps.HOME), ('Issues', steps.ISSUES),
                        ('Changes', steps.CHANGES)):
        text = judges.still_open(p.open(route, 2000))
        line = judges.first_line(text, OFFER)
        if line:
            found[name] = line
    return found


def still_offered(note, inst, p, before):
    recheck = p.open(steps.HOME, 2000) and p.button('^re-?check$')
    said = 'no re-check button'
    if recheck:
        recheck.click()
        p.page.wait_for_timeout(3000)
        said = judges.first_line(p.text(), re.compile('re-check failed|try again', re.I)) or 'ok'
    left = offers(p)
    others = judges.order(p.open(steps.ISSUES, 2000))  # an empty or broken page offers nothing
    ok = bool(before) and not left and 'counter' in others
    note.record('J-13', PASS if ok else FAIL, 'nothing asks for it again' if ok else
                f'60 s after the build still offered: {left or "nowhere"}; before the build: '
                f'{"offered" if before else "never offered"}; Issues still lists {others}',
                [f'offered before the build: {before or "nowhere"}', f'pressing Re-check: {said}',
                 f'psql: {steps.describe(steps.order_id_indexes(inst))}'])


def undo(note, inst, p):
    label, notes = steps.card_button(p, steps.UNDO, ORDER_ID,
                                     (steps.HOME, steps.CHANGES, steps.DID, steps.ISSUES))
    if label:
        said = steps.press(p)
        gone, waited = wait_for(lambda: not steps.order_id_indexes(inst), 60, 2)
        note.record('J-14', PASS if gone else FAIL, f'pressed "{label}": '
                    f'{steps.describe(steps.order_id_indexes(inst))} after {waited} s', [said])
        return
    action = inst.sql('select max(id) from sage.action_log')
    status, body = p.api('POST', f'/api/v1/actions/{action}/rollback', {})
    note.record('J-14', NOT_POSSIBLE, f'no page has an Undo for it; the API answers {status} '
                f'{body}', notes + [f'psql: {steps.describe(steps.order_id_indexes(inst))}'],
                bypass='POST /api/v1/actions/{id}/rollback')


def build(note, quick):
    with install('build') as inst, browser(inst) as p:
        steps.grant_by_hand(inst)
        steps.ask_first_by_api(p)
        wait_for(lambda: offers(p), 40, 3)
        label, _ = find_button(p)
        other = session(inst.db, 'shop_api', 'begin; update order_items set qty = qty where id = 1;'
                        f' select pg_sleep({LOCK_SECONDS}); commit;')
        time.sleep(1)
        builds = Builds(inst)
        start = time.time()
        answer = steps.press(p) if label else steps.approve_by_api(p)
        answered = time.time() - start
        good, _ = wait_for(lambda: has_valid(inst), max(5, LOCK_SECONDS + 30 - answered), 2)
        took = time.time() - start
        after_first(note, inst, label, answer, (answered, took), good, builds.stop())
        other.stdin.close()
        other.wait(60)
        leftovers(note, inst, p, label, good)


def observed_builds(rows):
    """Each parallel worker repeats the leader's SQL. Count only client statements.

    Preserve the full start time to distinguish two attempts on one connection,
    even if both started in the same second.
    """
    clients = set()
    for row in rows:
        pid, leader, started = row.split('|')
        if not leader:
            clients.add(f'{pid} since {started}')
    return sorted(clients)


def one_recorded_build(receipts):
    # Successful changes enter monitoring until verification finishes.
    return receipts in ('recorded|monitoring', 'recorded|success')


def build_receipts(inst):
    # Include failures. A fast retry could otherwise fall between activity samples.
    return inst.sql("""select e.state, a.outcome from sage.execution_attempt e
        left join sage.action_log a on a.id = e.action_id
        where e.operation ilike '%create%index%' and e.operation ilike '%order_items%'
        and e.operation ilike '%order_id%' order by e.id""")


class Builds(threading.Thread):
    """Looks every 2 s which CREATE INDEX pg_sage runs. More than one means the first was
    cancelled or gave up and another try hid it."""

    def __init__(self, inst):
        super().__init__(daemon=True)
        self.inst, self.seen, self.done = inst, set(), threading.Event()
        self.start()

    def run(self):
        while not self.done.wait(2):
            self.seen.update(psql(self.inst.db, BUILDING, check=False)[1].splitlines())

    def stop(self):
        self.done.set()
        self.join(10)
        return observed_builds(self.seen)


def after_first(note, inst, label, answer, times, good, builds):
    answered, took = times
    stop = inst.log_lines('emergency stop', 2)
    state = steps.describe(steps.order_id_indexes(inst))
    waited_for_real = took >= LOCK_SECONDS - 5
    if good:
        wait_for(lambda: one_recorded_build(build_receipts(inst)), 10, 0.5)
    receipts = build_receipts(inst)
    ok = good and waited_for_real and len(builds) == 1 and not stop
    ok = ok and one_recorded_build(receipts)
    seen = (f'finished after {took:.0f} s: {state}' if good else
            f'ended after {answered:.0f} s: {state}')
    if good and not waited_for_real:
        seen += ' (the other program never held it up, so this proves nothing)'
    if good and len(builds) != 1:
        seen += f'; observed {len(builds)} client statements: {builds}'
    if not one_recorded_build(receipts):
        seen += f'; build receipts: {receipts.splitlines() or "none"}'
    if stop:
        seen += '; the log calls it an emergency stop'
    note.record('J-10', PASS if ok else FAIL, seen, [f'answer: {str(answer)[:300]}', *stop,
                f'builds seen in pg_stat_activity: {", ".join(builds) or "none"}',
                'psql: ' + inst.sql("select outcome || ': ' || coalesce(rollback_reason, '') "
                                    'from sage.action_log order by id desc limit 1')],
                bypass='' if label else 'POST /api/v1/actions/execute')


def leftovers(note, inst, p, label, good):
    """J-11: a person whose first try failed tries once more; then the table must be clean."""
    tries, answer = 1, ''
    if not good:
        time.sleep(12)  # today the automatic "emergency stop" lifts itself after a few seconds
        again = steps.card_button(p, steps.AGAIN, ORDER_ID)[0] if label else None
        tries, answer = 2, steps.press(p) if again else steps.approve_by_api(p)
        wait_for(lambda: has_valid(inst), 15, 3)
    indexes = steps.order_id_indexes(inst)
    ok = len(indexes) == 1 and indexes[0][1]
    note.record('J-11', PASS if ok else FAIL, f'after {tries} '
                f'{"try" if tries == 1 else "tries"}: {steps.describe(indexes)}',
                [f'psql: {steps.describe(indexes)}', f'second answer: {answer}',
                 *inst.log_lines('execution failed.*already exists', 1)],
                bypass='' if label else 'POST /api/v1/actions/execute')
