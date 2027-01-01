import unittest

from visible import sample


class VisibleNotes(unittest.TestCase):
    def test_nested_note_and_stdout(self):
        entry = {"database": "jr_morning", "content_json": {"digest": {
            "headline": "Review two indexes", "sections": [
                {"title": "Needs you", "items": [{"label": "Duplicate on reports"}]}],
            "counts": {"needs_you": 2}, "gaps": ["Missing reports"]}},
            "delivery_status": {"stdout": {"status": "sent"}}}
        self.assertEqual(sample(200, entry), entry)
        self.assertIsNone(sample(502, entry))

    def test_no_raw_channel_errors(self):
        entry = {"delivery_status": {"digest": {"status": "suppressed_unchanged",
                                                "error": "private"}}}
        self.assertEqual(sample(200, entry), {"delivery_status": {
            "digest": {"status": "suppressed_unchanged"}}})
        self.assertEqual(sample(200, {"content_json": {"digest": None}}),
                         {"content_json": {"digest": None}})
