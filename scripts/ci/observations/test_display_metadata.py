"""Negative response checks for the standalone display receiver."""
import unittest

from visible import sample


class DisplayCompleteness(unittest.TestCase):
    def test_coverage_flags_are_not_a_clean_empty_read(self):
        item = {"partial": [{"database": "jr_advice", "error": "private"}],
                "truncated": True, "decisions": [], "as_of": "2026-12-31T20:01:00Z"}
        self.assertEqual(sample(200, item),
                         {**item, "partial": [{"database": "jr_advice"}]})
        self.assertIsNone(sample(500, item))

    def test_relation_samples_follow_real_response_names(self):
        data = {"snapshot": [{"schemaname": "public", "relname": "l2_history",
                              "n_live_tup": 55892, "n_dead_tup": 0,
                              "table_bytes": 1200000000, "last_analyze": None}]}
        self.assertEqual(sample(200, data), data)
        self.assertIsNone(sample(200, None))

    def test_display_reason_is_retained(self):
        data = {"sentence": "Check the order report", "state": "review",
                "human_reason": "verify space reuse", "total_capped": False}
        self.assertEqual(sample(200, data), data)
        self.assertEqual(sample(200, {"sentence": "https://invalid.example"}), {})
