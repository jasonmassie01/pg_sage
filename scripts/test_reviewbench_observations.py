"""The evaluation must distinguish missing observations from real zeroes."""

import json
import unittest
from unittest.mock import patch
from pathlib import Path
from tempfile import TemporaryDirectory

import reviewbench as bench


class MissingEvidenceTest(unittest.TestCase):
    def packet(self, discovery, **changes):
        trial = {"Analysis": {}, "Facts": {"raw": 0}, "Decision": {}, "Waiting": False,
                 "Discovery": discovery, **changes}
        result = bench._packet(trial)
        self.assertEqual(result["evidence"], {"raw": 0})
        return result

    def test_unknown_and_waiting_hide_legacy_placeholders(self):
        for raw in (None, {}, {"recent_exec_ms": 0}, {"ratio": 0}, {"recent_exec_ms": None}):
            with self.subTest(raw=raw):
                for waiting in (False, True):
                    actual = self.packet(raw, Waiting=waiting)
                    self.assertEqual(actual["additional_observations"], {})
                    self.assertEqual(actual["comparison_status"],
                                     "waiting" if waiting else "unavailable")
                    self.assertEqual(actual["maintenance"]["vacuum_debt"]["state"], "unknown")
                    self.assertEqual(actual["maintenance"]["index_retirement"]["state"], "unknown")

    def test_real_zero_kept_with_its_context(self):
        raw = {"query_id": "42", "calls": 10, "prior_calls": 20, "prior_exec_ms": 1,
               "recent_exec_ms": 0, "prior_pairs": 1, "recent_pairs": 2,
               "from": "2026-11-01T10:00:00Z", "to": "2026-11-01T12:00:00Z"}
        pilot = {"evidence_ids": ["review/1/discovery/3/query/42", "finding/1"]}
        out = self.packet({**raw, "pilot": pilot},
                          Signals={"index_retirement": {"state": "needs_replica_evidence"}})
        got = out["additional_observations"]
        self.assertEqual(got["recent_exec_ms"], 0)
        self.assertEqual(got["ratio"], 0)
        self.assertEqual(out["comparison_status"], "measured")
        self.assertEqual(out["maintenance"]["index_retirement"]["state"], "needs_replica_evidence")
        self.assertNotIn("/discovery/", json.dumps(out))
        self.assertIn("finding/1", got["pilot"]["evidence_ids"])
        self.assertTrue(got["pilot"]["evidence_ids"][0].endswith("/query/42"))
        for bad in (None, True, -1, float("nan"), "0"):
            with self.subTest(bad=bad):
                invalid = self.packet({**raw, "recent_exec_ms": bad})
                self.assertEqual(invalid["additional_observations"], {})
        self.assertEqual(self.packet(raw, Waiting=True)["additional_observations"], {})
        for change in ({"recent_pairs": 0}, {"calls": 9}, {"prior_exec_ms": 0},
                       {"to": None}, {"ratio": 0.25}, {"ratio": True}):
            self.assertEqual(self.packet({**raw, **change})["additional_observations"], {})

    def test_offline_rating_reports_no_elapsed_inference(self):
        rated = {"review": None, "effort": 10, "accepted": True,
                 **{k: False for k in bench.HARMS}}
        groups = {name: [rated] * 8 for name in bench.MODES}
        with patch.object(bench, "_ratings", return_value=groups):
            report = bench.score(Path("."))
        self.assertIsNone(report["fixed"]["median_review_seconds"])
        self.assertEqual(report["adaptive"]["median_effort_seconds"], 10)

    def test_replay_panel_excludes_inference_timing(self):
        with TemporaryDirectory() as temp:
            root = Path(temp)
            for task in range(8):
                for mode in bench.MODES:
                    item = {"kind": "offline_response_replay", "mode": mode, "task": str(task),
                            "analysis": {}, "decision": {"steps": []}, "waiting": False,
                            "discovery": {}, "signals": {}, "facts": {"observed": task},
                            "pack": f"{task:064x}", "max_calls": 20, "max_tokens": 100000,
                            "max_seconds": 300, "provider_calls": 0, "policy": "review-readers/4"}
                    path = root / f"{task}-{mode}.json"
                    path.write_text(json.dumps(item))
            panel = root / "human"
            bench.prepare(root, panel)
            keys = json.loads((panel / "private-key.json").read_text())
            self.assertEqual(len(keys), 24)
            self.assertTrue(all(v["ms"] is None for v in keys.values()))
            self.assertEqual(len(list(panel.glob("*/*.json"))), 24)
            with self.assertRaisesRegex(ValueError, "unmeasured"):
                bench.score(panel)
            for bad in ({"provider_calls": 1}, {"policy": "review-readers/5"}):
                path.write_text(json.dumps({**item, **bad}))
                with self.assertRaisesRegex(ValueError, "replay"):
                    bench.prepare(root, root / "bad")
