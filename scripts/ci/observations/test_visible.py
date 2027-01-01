import unittest
import visible


class DisplayRules(unittest.TestCase):
    def test_unmeasured(self):
        self.assertIsNone(visible.sample(503, {"findings": []}))
        self.assertIsNone(visible.sample(200, None))
        self.assertIsNone(visible.sample(200, "failure"))

    def test_fields(self):
        report = {"findings": [{"severity": "warning", "title": "l6_pine",
                                "description": "14 days to go", "internal": "omit"}]}
        value = visible.sample(200, report)
        self.assertEqual(value["findings"], [
            {"severity": "warning", "title": "l6_pine", "description": "14 days to go"}])

    def test_no_unknown_fields(self):
        self.assertEqual(visible.sample(200, {"findings": [], "extra": "ignored"}),
                         {"findings": []})
        self.assertEqual(visible.sample(200, {"title": "https://example.invalid"}),
                         {})
        self.assertEqual(visible.sample(200, []), [])

    def test_marker(self):
        self.assertTrue(visible.related("Capacity of public.l6_pine", ("l6_",)))
        self.assertFalse(visible.related("", ("l6_",)))
        self.assertFalse(visible.related("large", ("l6_",)))
