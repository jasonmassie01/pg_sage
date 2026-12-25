"""The 22 checks: what a person does, what the spec promises, what it closes."""
from dataclasses import dataclass, field


@dataclass
class Check:
    id: str
    title: str
    does: str
    expected: str
    findings: str
    tickets: str


def _c(num, title, does, expected, findings, tickets):
    return Check(f'J-{num:02}', title, does, expected, findings, tickets)


CHECKS = [
    _c(1, 'First sign-in', 'Opens the page, signs in with the password from the log, sets an own '
       'password.', 'Lands on Home, signed in, and Home speaks of this database.',
       'NOVICE-20', 'RUN-02, RUN-03'),
    _c(2, 'Home agrees with Issues', 'Reads the top of Home, then Issues.',
       'While Issues holds something to plan (ID counter, backup), Home is not calm and names it '
       '(K5, K8).', 'WEB-06, WORDS-06, FEATURES-12', 'UI-01, DET-02'),
    _c(3, 'The most urgent thing is first', 'Reads the first item on Home and on Issues.',
       'The ID counter or the backup question comes before the duplicate index (K6).',
       'DETECT-07, WORDS-05, FEATURES-05', 'DET-03, UI-01'),
    _c(4, 'One answer about the twin indexes', 'Reads which index to drop on Home, Issues and '
       'Changes.', 'Every page names the same copy (K5).',
       'DETECT-01, WORDS-01, WEB-05, WEB-M2, FEATURES-01', 'DET-02, DET-04'),
    _c(5, 'The backup question can be answered', 'Looks for "Who backs this up?" and answers it.',
       'The question takes an answer. After a reload it is not asked again and the answer can be '
       'read (K12).',
       'NOVICE-15, REVIEWAI-M2', 'BAK-01'),
    _c(6, 'Choosing "Ask me first"', 'Saves "Watch only", then picks "Ask me first".',
       'Both are saved, and a reload shows the last one (K1).',
       'POLICY-14, NOVICE-02', 'CHG-07, UI-05'),
    _c(7, 'Ask means ask', 'Waits for the missing index to ask for an answer.',
       'Within 60 s it waits for the person, with a button that can be pressed (K2).',
       'POLICY-01, POLICY-08, NOVICE-01', 'CHG-06, CHG-07, UI-04'),
    _c(8, 'Missing privilege comes with a script that works', 'Copies one script the page '
       'offers and runs it as the database administrator.',
       'After that one script pg_sage may build the index on this database, and it is no '
       'administrator.', 'NOVICE-09, NOVICE-12, API-14', 'CHG-16'),
    _c(9, 'Approving the missing index',
       'Presses the button on the missing index, which gets 60 s to appear.',
       'A valid index on order_items(order_id) exists.', 'NOVICE-01, POLICY-08, WEB-M1',
       'UI-03, UI-04, CHG-02'),
    _c(10, 'The build survives a 40 s open transaction', 'Approves the index while another '
       'program has an uncommitted update on the table for 40 s. Default settings.',
       'The first build waits, then finishes; nothing cancels or repeats it (K10).',
       'API-01, RUNTIME-15, API-02', 'CHG-01'),
    _c(11, 'No broken or double index left', 'Approves again if the first try failed, then looks '
       'at the table.', 'Exactly one valid index on order_id, no INVALID one.',
       'API-01, API-03', 'CHG-03'),
    _c(12, 'The result reads the same everywhere', 'Reads the result on Home, Changes, Issues and '
       'the list of what pg_sage did.', 'The same words of the spec on every page (K7, K9).',
       'NOVICE-08, EXEC-20, POLICY-09', 'CHG-10, UI-04'),
    _c(13, 'Finished work is no longer offered', 'Looks at Home 60 s after the index was built.',
       'Nothing asks for that index again; the other issues are still listed.',
       'FEATURES-M1, NOVICE-06, NOVICE-07', 'DET-04'),
    _c(14, 'Undo of the index', 'Presses Undo on the finished change.',
       'The index is gone again (K11).', 'POLICY-M1, EXEC-04', 'CHG-03, CHG-09'),
    _c(15, 'A lock pile-up is on Home within 110 s', 'Keeps Home open while 4 requests wait for '
       'one forgotten transaction.', 'The top of Home names the stuck work within 110 s (K8).',
       'SRE-03, NOVICE-05, WEB-06', 'UI-01, UI-06, INC-02'),
    _c(16, 'Right remedy for an idle transaction', 'Looks for what to do about it.',
       'A button that ends the idle session and lets the 4 requests go on; none of them is ended.',
       'SRE-02', 'INC-02, INC-03'),
    _c(17, 'Right remedy for a waiting ALTER TABLE', 'A migration waits behind a report; 4 '
       'requests queue behind the migration. Looks for what to do.',
       'A button that cancels the waiting ALTER TABLE; the report and the 4 requests go on.',
       'SRE-01, SRE-M2', 'INC-02'),
    _c(18, 'Emergency stop with seven tabs open', 'Opens seven tabs, presses Stop, confirms.',
       'The server has stopped changes within 5 s.', 'WEB-01', 'UI-08'),
    _c(19, 'Database unreachable is reported', 'Keeps Home open while the database goes away.',
       'Within 60 s the page says that this database cannot be reached (K13).',
       'SRE-04, RUNTIME-05', 'INC-01'),
    _c(20, 'The right password is not called wrong', 'Signs in during the outage.',
       'The page says that the database cannot be reached, not that the password is wrong.',
       'API-08, SRE-04', 'INC-01, RUN-07'),
    _c(21, 'A restart keeps everything', 'Restarts pg_sage with the same data directory.',
       'It starts; password, issues, permission and the saved model key are still there.',
       'DETECT-M6, FEATURES-09, SRE-20, API-05, RUNTIME-07', 'RUN-02, RUN-05'),
    _c(22, 'Alerting without a channel', 'Switches alerting on in Settings, saves, restarts.',
       'Refused with a reason, or harmless; the next start works.', 'FEATURES-02', 'RUN-01'),
]
BY_ID = {c.id: c for c in CHECKS}
PASS, FAIL, NOT_POSSIBLE, NOT_RUN = 'PASS', 'FAIL', 'NOT POSSIBLE', 'NOT RUN'


@dataclass
class Notebook:
    """What one part saw. A check nobody recorded is NOT RUN, never a pass."""
    results: dict = field(default_factory=dict)

    def record(self, id_, status, seen, evidence=(), bypass=''):
        if id_ in self.results:
            raise ValueError(f'{id_} recorded twice')
        if status == PASS and not evidence:
            raise ValueError(f'{id_}: a pass needs evidence')
        self.results[id_] = {'status': status, 'seen': seen, 'bypass': bypass,
                             'evidence': [str(e)[:400] for e in evidence]}
        print(f'  {id_} {status:12} {seen[:150]}', flush=True)
