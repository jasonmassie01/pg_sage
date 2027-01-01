import unittest

import visible


class CapturedAdvice(unittest.TestCase):
    def test_parked_plan_remains_readable(self):
        rows = {"decisions": [
            {"feature": "bloat_remediation", "target_object": "l2_history",
             "verdict": "parked", "evidence": {"bloat_source": "estimate",
                                              "heap_bytes": 1200000000},
             "reason": "Check reuse first.", "repeat_count": 3}
        ]}
        self.assertEqual(visible.sample(200, rows), rows)

    def test_error_does_not_become_a_quiet_control(self):
        self.assertIsNone(visible.sample(500, {"decisions": []}))
        self.assertEqual(visible.sample(200, {"decisions": []}), {"decisions": []})

    def test_suppress_irrelevant_raw_detail(self):
        value = visible.sample(200, {"recommendations": [
            {"title": "l2_queue", "unrelated": "not displayed", "reason": "https://invalid"}]})
        self.assertEqual(value, {"recommendations": [{"title": "l2_queue"}]})
