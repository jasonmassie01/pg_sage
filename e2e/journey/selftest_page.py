"""Shows that the page reading and pressing can succeed: a made-up page written as the spec asks.
Needs a browser, no database: python -B selftest_page.py"""
import re
import unittest
from types import SimpleNamespace

from playwright.sync_api import sync_playwright

import judges
import steps
from checks import FAIL, PASS, Notebook
from kit import Person
from parts_first import backup_question

PAGE = """<!doctype html><body><header><button>Stop changes</button></header><main>
<h1>Nothing is broken right now. 2 things to plan.</h1>
<article><h2>tickets is running out of ID numbers</h2><button>Show the steps</button>
<button onclick="document.title='wrong card'">Do it</button></article>
<article><h2>Deleting from orders reads all of order_items</h2>
<p>Done, checking that it helps</p>
<details><summary>Details</summary><pre>CREATE INDEX CONCURRENTLY order_items_order_id_fk_idx
ON public.order_items (order_id);</pre></details>
<button onclick="document.getElementById('d').showModal()">Do it<span
style="position:absolute;clip-path:inset(50%)">: add one index on order_items</span></button>
<button>Not now</button></article>
<article><h2>Index on customers</h2><p>Done, it helped</p><button disabled>Undo</button></article>
<article><h2>orders is blocked, and 4 sessions must wait</h2>
<details><summary>Details</summary><code>SELECT pg_terminate_backend(41);</code></details>
<button>End that session</button></article>
<dialog id="d"><p>Build the index?</p>
<button onclick="document.title='pressed'; document.getElementById('d').close()"
>Add the index</button>
<button>Go back</button></dialog></main></body>"""
# The backup question three times: the answer is kept and shown, forgotten, kept but not shown.
BACKUP = """<!doctype html><body><main><h1>shop</h1><div id="c"></div><script>
const kept = () => localStorage.getItem('who');
function answer(w) { if (%(store)s) localStorage.setItem('who', w); c.innerHTML = 'Saved.' }
c.innerHTML = kept() ? '%(after)s' : `<h2>pg_sage cannot see a backup of shop</h2>
<p>Tell pg_sage who backs this up.</p><button onclick="c.innerHTML = ''">Not now</button>
<button onclick="answer('host')">My host does</button>`</script></main></body>"""
KNOWN = 'Your host makes them. No restore tested yet.'


class PageSteps(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.playwright = sync_playwright().start()
        cls.browser = cls.playwright.chromium.launch()
        context = cls.browser.new_context()
        cls.body = PAGE
        context.route('**/*', lambda r: r.fulfill(content_type='text/html', body=cls.body))
        cls.p = Person(SimpleNamespace(base='http://journey.test'), context)

    @classmethod
    def tearDownClass(cls):
        cls.browser.close()
        cls.playwright.stop()

    def test_undo_requires_a_reason_and_exact_database(self):
        old = self.p.inst
        try:
            self.p.inst = SimpleNamespace(base=old.base, db='jr_shop')
            for database, want in [('jr_shop', 'done'), ('other', 'waiting')]:
                type(self).body = """<title>waiting</title><dialog open>
                  <textarea data-testid="confirm-dialog-reason" id="why"></textarea>
                  <input data-testid="confirm-dialog-phrase" id="db"
                    oninput="go.disabled = why.value.length < 3 || db.value !== '%s'">
                  <button id="go" disabled onclick="document.title='done'">Undo</button>
                  </dialog>""" % database
                self.p.open(steps.HOME, 100)
                steps.confirm(self.p)
                self.assertEqual(self.p.page.title(), want)
        finally:
            self.p.inst = old
            type(self).body = PAGE
            self.p.page.goto('about:blank')

    def test_backup_answer_must_be_kept_and_shown(self):
        for store, after, want in (('true', KNOWN, PASS), ('false', KNOWN, FAIL),
                                   ('true', 'All clear.', FAIL)):
            type(self).body = BACKUP % {'store': store, 'after': after}
            self.p.open(steps.HOME, 100)
            self.p.page.evaluate('localStorage.clear()')
            note = Notebook()
            backup_question(note, self.p)
            self.assertEqual(note.results['J-05']['status'], want, (store, after))
        type(self).body = PAGE
        self.p.page.goto('about:blank')

    def test_backup_select_saves_the_owner_not_the_wizard_step(self):
        for store, want in (("true", PASS), ("false", FAIL)):
            type(self).body = """<!doctype html><main><h2>Who backs up shop?</h2>
              <button onclick="document.title='wrong'">I saved my answer, continue</button>
              <fieldset><label>Who makes the backups?
              <select id="who"><option value="">Choose one</option>
              <option value="host">My host does it</option></select></label>
              <button onclick="if (%s) localStorage.setItem('who',who.value)">
              Save answer</button></fieldset></main>
              <script>who.value=localStorage.getItem('who') || ''</script>""" % store
            self.p.open(steps.HOME, 100)
            self.p.page.evaluate('localStorage.clear()')
            note = Notebook()
            backup_question(note, self.p)
            self.assertEqual(note.results['J-05']['status'], want, store)
        type(self).body = PAGE
        self.p.page.goto('about:blank')

    def test_press_the_button_of_the_right_card(self):
        label, _ = steps.card_button(self.p, steps.APPROVE, 'order_items', (steps.HOME,))
        self.assertEqual(label, 'Do it')
        steps.press(self.p)
        self.assertEqual(self.p.page.title(), 'pressed')

    def test_disabled_and_absent_buttons(self):
        label, notes = steps.card_button(self.p, steps.UNDO, 'customers', (steps.HOME,))
        self.assertIsNone(label)
        self.assertIn('disabled', notes[0])
        self.assertIsNone(steps.card_button(self.p, steps.APPROVE, 'nowhere', (steps.HOME,))[0])

    def test_session_button_is_not_the_emergency_stop(self):
        from parts_trouble import SESSION_BUTTON, SESSION_CARD
        label, _ = steps.card_button(self.p, SESSION_BUTTON, SESSION_CARD, (steps.HOME,))
        self.assertEqual(label, 'End that session')

    def test_words_about_one_change_only(self):
        self.p.open(steps.HOME, 100)
        text = steps.own_text(self.p, 'order_items', 'tickets|customers|blocked')
        self.assertIn('Done, checking that it helps', text)
        self.assertNotIn('Done, it helped', text)

    def test_folds_are_opened(self):
        self.assertNotIn('pg_terminate_backend', self.p.open(steps.HOME, 100))
        text = steps.read(self.p, steps.HOME)
        self.assertEqual(judges.remedy([text], '41', 'terminate'), (['terminate'], []))
        self.assertRegex(text, re.compile('CREATE INDEX CONCURRENTLY order_items', re.I))


if __name__ == '__main__':
    unittest.main()
