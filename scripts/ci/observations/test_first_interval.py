import unittest
from visible import sample


class FirstInterval(unittest.TestCase):
    def test_same_identifier_and_window(self):
        row = {"queryid": "9007199254740993", "intervals": 21, "epoch_breaks": 0,
               "mean_time_ms": 50.5, "recent_slowdown": {
                   "mean_ms": 320.5, "baseline_ms": 5, "calls": 9, "prior_calls": 80}}
        public = {"until": "2027-01-01T02:19:00Z", "queries": [row]}
        self.assertEqual(sample(200, public), public)
        self.assertIsNone(sample(503, public))

    def test_no_statement_or_history(self):
        self.assertEqual(sample(200, {"queries": []}), {"queries": []})
        self.assertIsNone(sample(200, None))
        self.assertEqual(sample(200, {"query": "sensitive"}), {})
