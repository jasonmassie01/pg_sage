"""Checks the checks: every judgement must say yes to a page written as the spec asks and no to
an empty page, to today's page and to near misses. No database, no browser: python -B selftest.py"""
import re
import unittest

import judges
import steps
from checks import CHECKS, PASS, Notebook
from parts_change import is_grant_script

# The good pages use the words of chapters 02 and 03.
GOOD_HOME = """Nothing is broken right now. 2 things to plan, 2 to tidy up.
Setup: 1 of 5 done
What to do
pg_sage cannot see a backup of shop
If the server breaks, you could lose all your data. Tell pg_sage who backs this up.
tickets is running out of ID numbers
At the limit, new rows in tickets cannot be saved.
Deleting from orders reads all of order_items
What pg_sage did
No changes yet."""
GOOD_ISSUES = """5 open issues on shop, the most urgent first.
Plan
pg_sage cannot see a backup of shop
tickets is running out of ID numbers
Tidy up
orders has two copies of the same index
DROP INDEX CONCURRENTLY "public"."idx_orders_status_b";
Deleting from orders reads all of order_items"""
OLD_HOME = """shop
No action due
No follow-up due
Set up pg_sage
First look
Duplicate index public.idx_orders_status_b
DROP INDEX CONCURRENTLY public.idx_orders_status_b;
Sequence public.tickets_id_seq is 88% used"""
OLD_ISSUES = """Two indexes appear to duplicate each other
DROP INDEX CONCURRENTLY "public"."idx_orders_status_a";
An ID counter is nearly full
Local WAL archiving is not configured"""
# Chapter 04, section 11.2, shortened: one script with its own transaction and comments.
SCRIPT = """-- Run once as postgres, connected to shop.
BEGIN;
SET LOCAL lock_timeout = '2s';
CREATE ROLE shop_owner NOLOGIN;
GRANT shop_owner TO CURRENT_USER WITH INHERIT TRUE;   -- so that postgres keeps its rights
ALTER TABLE public.order_items OWNER TO shop_owner;
GRANT shop_owner TO sage_agent WITH INHERIT TRUE;
DO $$ BEGIN GRANT pg_signal_backend TO sage_agent WITH INHERIT TRUE;
EXCEPTION WHEN insufficient_privilege THEN RAISE NOTICE 'An administrator must do it.'; END $$;
COMMIT;"""


class Judgements(unittest.TestCase):
    def test_parallel_build_counts_client_statements(self):
        from parts_change import observed_builds
        first = '132||2026-12-24 19:26:56.719312+00'
        worker = '133|132|2026-12-24 19:26:56.719318+00'
        again = '132||2026-12-24 19:26:56.929410+00'
        second = '207||2026-12-24 19:26:56.719312+00'
        self.assertEqual(observed_builds([]), [])
        self.assertEqual(observed_builds([worker]), [])
        self.assertEqual(observed_builds([first, worker, first]),
                         ['132 since 2026-12-24 19:26:56.719312+00'])
        self.assertEqual(len(observed_builds([first, worker, again])), 2)
        self.assertEqual(len(observed_builds([first, second, worker])), 2)

    def test_build_receipt_exposes_fast_retries(self):
        from parts_change import one_recorded_build
        self.assertTrue(one_recorded_build('recorded|monitoring'))
        self.assertTrue(one_recorded_build('recorded|success'))
        for bad in ('', 'failed|failed', 'indeterminate|', 'executed_but_unrecorded|',
                    'failed|failed\nrecorded|success', 'recorded|success\nrecorded|success'):
            self.assertFalse(one_recorded_build(bad), bad)

    def test_home_agrees(self):
        self.assertTrue(judges.home_agrees(GOOD_HOME, GOOD_ISSUES)[0])
        for home, issues in ((OLD_HOME, OLD_ISSUES), ('', ''), ('', GOOD_ISSUES),
                             (GOOD_HOME, ''), ('All clear\n' + GOOD_HOME, GOOD_ISSUES)):
            self.assertFalse(judges.home_agrees(home, issues)[0], home[:30])

    def test_a_note_about_the_checks_names_no_problem(self):
        note = 'Nothing is broken right now.\nBackups, space, speed and safety were checked.\n'
        twin = (note + 'orders has two copies of the same index\n'
                'tickets is running out of ID numbers')
        self.assertFalse(judges.home_agrees(note, 'pg_sage cannot see a backup of shop')[0])
        self.assertFalse(judges.urgent_first(twin, GOOD_ISSUES)[0])

    def test_four_cards_and_a_count_may_leave_one_out(self):
        full = 'pg_sage cannot see a backup of shop\n2 more issues'
        self.assertTrue(judges.home_agrees(full, GOOD_ISSUES)[0])
        self.assertFalse(judges.home_agrees('2 more issues', GOOD_ISSUES)[0])

    def test_solved_issues_are_not_open(self):
        issues = 'Tidy up\norders has two copies of the same index\nSolved 1\npublic.tickets'
        self.assertEqual(judges.order(judges.still_open(issues)), ['twin index'])

    def test_urgent_first(self):
        self.assertTrue(judges.urgent_first(GOOD_HOME, GOOD_ISSUES)[0])
        for home, issues in ((OLD_HOME, OLD_ISSUES), ('', ''), (GOOD_HOME, OLD_ISSUES)):
            self.assertFalse(judges.urgent_first(home, issues)[0])

    def test_one_twin(self):
        same = 'DROP INDEX CONCURRENTLY "public"."idx_orders_status_b";'
        self.assertTrue(judges.one_twin({'Home': same, 'Issues': GOOD_ISSUES})[0])
        self.assertTrue(judges.one_twin({'Home': '', 'Issues': GOOD_ISSUES})[0])
        self.assertFalse(judges.one_twin({'Home': OLD_HOME, 'Issues': OLD_ISSUES})[0])
        self.assertFalse(judges.one_twin({'Home': '', 'Issues': ''})[0])
        both = same + '\n' + OLD_ISSUES
        self.assertFalse(judges.one_twin({'Home': '', 'Issues': both})[0])

    def test_remedy(self):
        text = 'SELECT pg_cancel_backend(12) ... pg_terminate_backend( 34 )'
        self.assertEqual(judges.remedy([text], '34', 'terminate'), (['terminate'], ['cancel 12']))
        self.assertEqual(judges.remedy([text], '12', 'any'), (['cancel'], ['terminate 34']))
        self.assertEqual(judges.remedy(['pg_cancel_backend(34)'], '34', 'terminate'), ([], []))
        guarded = 'SELECT pg_terminate_backend(a.pid)\nFROM pg_stat_activity a\nWHERE a.pid = 34'
        self.assertEqual(judges.remedy([guarded], '34', 'terminate'), (['terminate'], []))
        self.assertEqual(judges.remedy([''], '34', 'any'), ([], []))

    def test_result_words(self):
        done = 'Index on order_items\nDone, checking that it helps'
        self.assertTrue(judges.result_words({'Home': done, 'Changes': done, 'Issues': ''})[0])
        for pages in ({'Home': done, 'Changes': ''}, {'Home': '', 'Changes': ''},
                      {'Home': done, 'Changes': 'Verifying result'},
                      {'Home': done, 'Changes': 'Done, it helped'},
                      {'Home': 'Verifying result', 'Changes': 'Verifying result'}):
            self.assertFalse(judges.result_words(pages)[0], pages)

    def test_outage(self):
        for good in ('pg_sage cannot reach your database since 14:02.',
                     'pg_sage cannot reach shop',
                     'pg_sage cannot reach its database. Your password was not checked.',
                     'Postgres is down or refuses connections.'):
            self.assertTrue(judges.names_outage(good, 'shop'), good)
        for bad in ('', 'Session store unavailable, retrying. You are still signed in.',
                    'pg_sage cannot reach its control database to check your sign-in',
                    'invalid credentials', 'shop is connected'):
            self.assertEqual(judges.names_outage(bad, 'shop'), '', bad)

    def test_stuck_work(self):
        for good in ('orders is blocked, and 4 sessions must wait',
                     'A change to orders is holding up 4 sessions',
                     '4 requests are stuck right now', '5 requests have waited 6 minutes for it',
                     'Lock chain: root blocker pid 20048 (active) blocks 4 sessions'):
            self.assertTrue(judges.STUCK_WORK.search(good), good)
        for bad in ('Everything else queues for approval or is blocked by policy.', '',
                    'No requests or changes in this window.', '2 requests waiting for approval',
                    'No sessions are blocked right now.', '0 requests are stuck',
                    *OLD_HOME.splitlines()):
            self.assertFalse(judges.STUCK_WORK.search(bad), bad)


    def test_wrong_password(self):
        for bad in ('invalid credentials', 'That email or password is not right.'):
            self.assertTrue(judges.WRONG_PASSWORD.search(bad), bad)
        good = 'pg_sage cannot reach its database since 14:02. Your password was not checked.'
        self.assertFalse(judges.WRONG_PASSWORD.search(good))

    def test_button_words(self):
        for words, good, bad in (
                (steps.APPROVE, 'Do it\n: add one index on order_items', 'Do it later'),
                (steps.APPROVE, 'Approve and run…', 'Approve and stop asking'),
                (steps.UNDO, 'Undo: Added an index to order_items', 'Undo history')):
            self.assertTrue(re.search(words, good, re.I), good)
            self.assertFalse(re.search(words, bad, re.I), bad)

    def test_grant_script(self):
        self.assertTrue(is_grant_script(SCRIPT))
        self.assertTrue(is_grant_script('GRANT pg_monitor TO sage_agent;'))
        for bad in ('', '-- grant the owner role by hand', 'DROP TABLE orders;',
                    'GRANT pg_monitor TO sage_agent; DELETE FROM orders;',
                    "DO $$ BEGIN EXECUTE 'drop table orders'; END $$;"):
            self.assertFalse(is_grant_script(bad), bad)


class Records(unittest.TestCase):
    def test_pass_needs_evidence_and_no_second_answer(self):
        note = Notebook()
        with self.assertRaises(ValueError):
            note.record('J-01', PASS, 'trust me')
        note.record('J-01', PASS, 'seen', ['a line'])
        with self.assertRaises(ValueError):
            note.record('J-01', PASS, 'again', ['a line'])

    def test_ids_are_unique_and_complete(self):
        self.assertEqual([c.id for c in CHECKS], [f'J-{n:02}' for n in range(1, len(CHECKS) + 1)])
        self.assertTrue(all(c.does and c.expected and c.findings and c.tickets for c in CHECKS))


if __name__ == '__main__':
    unittest.main()
