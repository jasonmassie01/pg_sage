import unittest

import visible


class ObservedSlow(unittest.TestCase):
    def test_explanation_and_identity_survive(self):
        finding = {"category": "slow_query", "query_id": "-234324",
                   "detail": {"interval_mean_ms": 2111, "interval_calls": 9,
                              "execution_change": "Rows increased."}}
        self.assertEqual(visible.sample(200, {"findings": [finding]}),
                         {"findings": [finding]})

    def test_unsupported_status(self):
        self.assertIsNone(visible.sample(401, []))
        self.assertIsNone(visible.sample(404, {"queries": []}))

    def test_no_secrets_in_nested_projection(self):
        item = {"queries": [{"id": "1", "fingerprint": "query", "raw": "hidden",
                             "query_preview": "https://example.invalid/path"}]}
        self.assertEqual(visible.sample(200, item), {"queries": [{"id":"1", "fingerprint":"query"}]})
