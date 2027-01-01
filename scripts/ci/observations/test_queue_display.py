import unittest

import visible


class QueueDisplay(unittest.TestCase):
    def test_separate_repeated_incidents(self):
        data = {"active_incidents": [
            {"id": 33, "family": "lock_chain", "root_cause": "queue",
             "details": {"blocked_count": 5, "table": "l5_cart", "chain_depth": 6}},
            {"id": 35, "family": "lock_chain", "root_cause": "queue",
             "details": {"blocked_count": 3, "table": "l5_payment"}}]}
        self.assertEqual(visible.sample(200, data), data)

    def test_incomplete_read_retains_coverage(self):
        data = {"available": False, "incomplete": True, "incidents": []}
        self.assertEqual(visible.sample(200, data), data)

    def test_no_raw_sessions(self):
        value = visible.sample(200, {"incidents": [{"id": 1, "raw_command": "hidden"}]})
        self.assertEqual(value, {"incidents": [{"id": 1}]})
