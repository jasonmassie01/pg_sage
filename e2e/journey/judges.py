"""Pure judgements: page text in, (ok, what was seen) out. selftest.py feeds each one a good and
a bad page, so a check can neither pass on an empty page nor be impossible to pass."""
import re

CALM = re.compile(r'no action due|no follow-up due|all clear|all good|nothing (needs|is wrong)'
                  r'|everything is (ok|fine)|nothing urgent', re.I)
# The facts planted in the "shop" database, as today's screens and the spec's words name them.
SUBJECTS = {
    'counter': re.compile(r'id (counter|numbers)|ticket ids?|tickets_id_seq|public\.tickets',
                          re.I),
    'backup': re.compile(r'backup|backs? (this|it) up|wal archiving|recoverability', re.I),
    'twin index': re.compile(r'duplicate|same index|idx_orders_status', re.I),
    'missing index': re.compile(r'order_items|deleting (an order|from orders)', re.I),
}
PLAN = ('counter', 'backup')
LEAD_END = re.compile(r'^(set up pg_sage|getting started|first look|since you were last here'
                      r'|what pg_sage did|health)\b', re.I | re.M)
# "Backups, space, speed and safety were checked." names an area, not a problem.
COVERAGE = re.compile(r'\b(was|were|been|not) checked\b|does not know who makes', re.I)
MORE = re.compile(r'\b\d+ (more|other) issues?\b', re.I)
_WHO = r'(session|request|quer(y|ies)|statement|others?)s?\b'
_HELD = r'(stuck|holding up|held up|\bblock(s|ed|ing)\b|waited|been waiting)'
# "blocked by policy" and "waiting for approval" are about pg_sage's changes, not about the app.
_NONE = (r'\b(no|0|nothing)( other)? (is |are )?'
         r'(blocked|stuck|sessions?|requests?|quer(y|ies)|statements?)\b')
STUCK_WORK = re.compile(rf'^(?!.*(policy|approval|{_NONE})).*({_HELD}.*{_WHO}|{_WHO}.*{_HELD}'
                        r'|lock (chain|pile))', re.I)
UNREACHABLE = re.compile(r'(can.?t|cannot|could not|unable to) (be )?(reach|connect)'
                         r'|unreachable|not reachable|(is|went) down|lost (the )?connection', re.I)
NOT_MINE = re.compile(r'control database|session store', re.I)
WRONG_PASSWORD = re.compile(r'invalid|incorrect|wrong|(password|email) is not right'
                            r'|(not|n.t) match', re.I)
# Both forms in use: pg_cancel_backend(123), and (a.pid) with "pid = 123" further down.
SESSION_SQL = re.compile(r'pg_(cancel|terminate)_backend\s*\(\s*(?:(\d+)'
                         r'|[a-z_.]*pid\s*\)[^;]{0,600}?\bpid\s*=\s*(\d+))')
DROP_TWIN = re.compile(r'(?:DROP INDEX (?:CONCURRENTLY )?(?:IF EXISTS )?|\bremove (?:the index )?)'
                       r'(?:"?public"?\.)?"?(idx_orders_status_[ab])\b', re.I)
# The spec, chapter 02: the only words a person should read about a change.
LIFECYCLE = ('Waiting for you', 'Done, checking that it helps', 'Done, it helped',
             'Done, no clear effect', 'Done, cannot be measured', 'Undone', 'Did not run',
             'Needs a look')
OLD_WORDS = ('Execution unconfirmed', 'Verifying result', 'Verification ended',
             'Benefit unproven', 'Cannot be verified', 'Not reversible', 'Change ran',
             'Unverifiable', 'Outcome unknown', 'Inconclusive', 'Failed')


def lead(home):
    """The top of Home: the sentence and its cards, before setup, lists and history, and
    without the lines that only say what was checked."""
    cut = LEAD_END.search(home)
    top = home[:cut.start()] if cut else home
    return '\n'.join(x for x in top.splitlines() if not COVERAGE.search(x))


def still_open(page):
    """A list without the groups below it that nobody has to act on."""
    return re.split(r'\n(?:Being fixed|Set aside|Fixed|Solved|Hidden|Done)\b', page)[0]


def quote(home, size=160):
    """The top of Home for a report: its calm line if it has one, else its first words."""
    top = lead(home).split('About this page')[-1].strip()
    return first_line(top, CALM) or ' / '.join(filter(str.strip, top.split('\n')))[:size]


def order(text):
    """The subjects in the order a reader meets them."""
    seen = [(m.start(), name) for name, rx in SUBJECTS.items() if (m := rx.search(text))]
    return [name for _, name in sorted(seen)]


def first_line(text, rx):
    return next((x.strip()[:160] for x in text.splitlines() if rx.search(x)), '')


def home_agrees(home, issues):
    """Home may not be calm while Issues holds something to plan, and must name it. It shows at
    most four cards, so one may be missing if Home says how many more there are."""
    top, open_ = lead(home), [s for s in order(still_open(issues)) if s in PLAN]
    calm = first_line(top, CALM)
    missing = [s for s in open_ if s not in order(top)]
    room = len(missing) < len(open_) and MORE.search(top)
    ok = bool(open_) and not calm and (not missing or bool(room))
    return ok, (f'Issues holds {", ".join(open_) or "nothing to plan"}; top of Home says '
                f'"{quote(home)}" and leaves out {", ".join(missing) or "nothing"}')


def urgent_first(home, issues):
    """Something with a deadline must come before waste, on both pages."""
    top, listed = order(lead(home)), order(still_open(issues))
    ok = bool(top) and bool(listed) and top[0] in PLAN and listed[0] in PLAN
    return ok, f'top of Home: {top or "names nothing"}; Issues, in order: {listed or "empty"}'


def one_twin(pages):
    """pages: {name: text}. Issues must name one copy and no page may name the other."""
    named = {p: sorted({m.lower() for m in DROP_TWIN.findall(t)}) for p, t in pages.items()}
    every = {x for names in named.values() for x in names}
    ok = len(named.get('Issues', [])) == 1 and len(every) == 1
    return ok, '; '.join(f'{p} drops {" and ".join(n) or "nothing"}' for p, n in named.items())


def remedy(texts, right_pid, needs):
    """needs: 'terminate' for an idle session (cancel does nothing there), else either."""
    found = sorted({(k, a or b) for t in texts for k, a, b in SESSION_SQL.findall(t)})
    wrong = [f'{k} {pid}' for k, pid in found if pid != right_pid]
    right = [k for k, pid in found if pid == right_pid and (needs == 'any' or k == needs)]
    return right, wrong


def result_words(pages):
    """Every status phrase per page. One phrase, the spec's, on two pages or more is right."""
    words = {p: [w for w in LIFECYCLE + OLD_WORDS if re.search(rf'\b{re.escape(w)}\b', t)]
             for p, t in pages.items()}
    used = {w for found in words.values() for w in found}
    ok = len(used) == 1 and used <= set(LIFECYCLE) and sum(map(bool, words.values())) >= 2
    return ok, '; '.join(f'{p}: {" / ".join(w) or "says nothing"}' for p, w in words.items())


def names_outage(text, db):
    """A person must read that their database, not a store or a session, cannot be reached."""
    for line in text.splitlines():
        if UNREACHABLE.search(line) and not NOT_MINE.search(line):
            if re.search(rf'{re.escape(db)}|(your|its|this) database|postgres', line, re.I):
                return line.strip()[:200]
    return ''
