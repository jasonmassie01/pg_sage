import unittest
import receiver


class DigestReceipt(unittest.TestCase):
    def test_all_display_formats(self):
        expected = {
            b"pg_sage digest (Tuesday)": "daily",
            b"pg_sage digest \xc2\xb7 demo (Tuesday)": "daily",
            b"Last 7 days \xc2\xb7 demo (Wednesday)": "weekly",
            b"# pg_sage fleet digest: 3 databases": "fleet",
            b"# pg_sage fleet digest \xc2\xb7 17 databases": "fleet",
        }
        for raw, category in expected.items():
            self.assertEqual(receiver.family(raw), category)

    def test_do_not_treat_an_ordinary_log_line_as_a_receipt(self):
        for s in (b"DEBUG: pg_sage digest", b"Last 7 days are fine", b"", b"not a message",
                  b'{"message":"# pg_sage fleet digest"}'):
            self.assertIsNone(receiver.family(s))
