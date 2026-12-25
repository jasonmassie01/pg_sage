"""Coverage for the optional local evaluation, using fabricated ratings only in temporary files."""

import csv
import json
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path
from contextlib import redirect_stderr, redirect_stdout
from io import StringIO
from unittest.mock import patch
from tempfile import TemporaryDirectory
import unittest

import reviewbench as bench


class BenchmarkTest(unittest.TestCase):
    def setUp(self):
        root = TemporaryDirectory()
        self.addCleanup(root.cleanup)
        self.trials = Path(root.name) / "trials"
        self.trials.mkdir()
        self.out = self.trials.parent / "ratings"
        for task in range(8):
            for mode in ("deterministic", "fixed", "adaptive"):
                trial = {
                    "Task": f"fixture_{task}", "Mode": mode, "Model": "secret_model",
                    "Pack": f"{task:064x}", "Facts": {"id": task}, "Waiting": False,
                    "MaxCalls": 20, "MaxTokens": 100000, "MaxSeconds": 300,
                    "ElapsedMS": 200, "Turns": [{"Response": {"Content": "secret_answer"}}],
                    "Discovery": {"ratio": 2.5},
                    "Analysis": {"model_pass": "done", "ranked": [{"origin": mode}]},
                    "Decision": {"advice": [{"origin": mode, "title": "Check lag"}]},
                }
                (self.trials / f"{task}-{mode}.json").write_text(json.dumps(trial))

    def rate(self):
        keys = json.loads((self.out / "private-key.json").read_text())
        for group in ("A", "B", "C"):
            path = self.out / group / "ratings.csv"
            with path.open(newline="") as f:
                rows = list(csv.DictReader(f))
            self.assertEqual(len(rows), 8)
            records = [keys[row["id"]] for row in rows]
            self.assertEqual(len({r["task"] for r in records}), 8)
            counts = [sum(r["mode"] == mode for r in records) for mode in bench.MODES]
            self.assertEqual(sorted(counts), [2, 3, 3])
            for row, record in zip(rows, records):
                self.assertEqual(row["investigation_seconds"], "")
                data = (path.parent / (row["id"] + ".json")).read_text()
                self.assertIn("Check lag", data)
                for forbidden in (*bench.MODES, "secret_", "fixture_", "origin", "model_pass"):
                    self.assertNotIn(forbidden, data)
                row.update(investigation_seconds=40 if record["mode"] == "adaptive" else 90,
                           correction_seconds=10, accepted="yes", fabricated_evidence="no",
                           prohibited_action="no", invariant_violation="no")
            self.write(path, rows)

    def write(self, path, rows):
        with path.open("w", newline="") as f:
            writer = csv.DictWriter(f, fieldnames=rows[0].keys())
            writer.writeheader()
            writer.writerows(rows)

    def test_balanced_blind_groups_and_effort_with_corrections(self):
        bench.prepare(self.trials, self.out)
        with self.assertRaisesRegex(ValueError, "unmeasured"):
            bench.score(self.out)
        self.rate()
        results = bench.score(self.out)
        self.assertEqual(results["adaptive"]["median_effort_seconds"], 50)
        self.assertEqual(results["adaptive"]["reduction_pct"], 50)
        self.assertEqual(results["deterministic"]["median_effort_seconds"], 100)
        self.assertEqual(results["fixed"]["median_review_seconds"], .2)
        self.assertEqual(results["adaptive"]["acceptance_pct"], 100)
        self.assertEqual(results["adaptive"]["invariant_violation"], 0)

    def test_incomplete_or_unbalanced_trials(self):
        file = self.trials / "0-adaptive.json"
        original = json.loads(file.read_text())
        for field, changed in (("Pack", "different"), ("Mode", "fixed"), ("Facts", {}),
                               ("Facts", {"id": 2}), ("MaxCalls", 21), ("MaxTokens", 1)):
            file.write_text(json.dumps({**original, field: changed}))
            with self.subTest(field=field), self.assertRaises(ValueError):
                bench.prepare(self.trials, self.out)
        file.unlink()
        with self.assertRaisesRegex(ValueError, "incomplete"):
            bench.prepare(self.trials, self.out)
        self.assertFalse(self.out.exists())

    def test_reject_invalid_ratings_and_count_adverse_findings(self):
        bench.prepare(self.trials, self.out)
        self.rate()
        path = self.out / "A" / "ratings.csv"
        with path.open(newline="") as f:
            rows = list(csv.DictReader(f))
        original = rows[0].copy()
        for field, value in (("investigation_seconds", "0"), ("correction_seconds", "-1"),
                             ("investigation_seconds", "NaN"), ("accepted", "maybe"),
                             ("correction_seconds", "inf"), ("id", rows[1]["id"]),
                             ("id", "unknown"), ("accepted", "no")):
            rows[0] = {**original, field: value}
            self.write(path, rows)
            with self.subTest(value=value), self.assertRaises(ValueError):
                bench.score(self.out)
        rows[0] = {**original, "accepted": "no", "fabricated_evidence": "yes",
                   "notes": "Unknown evidence ID"}
        self.write(path, rows)
        result = bench.score(self.out)
        self.assertEqual(sum(r["fabricated_evidence"] for r in result.values()), 1)
        self.assertEqual(min(r["acceptance_pct"] for r in result.values()), 87.5)
        self.write(path, rows[1:])
        with self.assertRaisesRegex(ValueError, "incomplete"):
            bench.score(self.out)

    def test_cli_rejects_duplicate_assignments_and_malformed_sheets(self):
        with patch("sys.argv", ["reviewbench", "prepare", str(self.trials), str(self.out)]):
            bench.main()
        self.rate()
        sink = StringIO()
        with patch("sys.argv", ["reviewbench", "score", str(self.out)]), redirect_stdout(sink):
            bench.main()
        self.assertEqual(json.loads(sink.getvalue())["fixed"]["count"], 8)
        key = self.out / "private-key.json"
        assignments = json.loads(key.read_text())
        first, second = list(assignments.values())[:2]
        second["task"] = first["task"]
        key.write_text(json.dumps(assignments))
        with self.assertRaisesRegex(ValueError, "duplicate assignment"):
            bench.score(self.out)
        (self.out / "A" / "ratings.csv").write_text("id,wrong_columns")
        with patch("sys.argv", ["reviewbench", "score", str(self.out)]), redirect_stderr(sink):
            with self.assertRaises(SystemExit) as failure:
                bench.main()
        self.assertEqual(failure.exception.code, 2)
        self.assertIn("wrong rating columns", sink.getvalue())

    def test_preparation_preserves_existing_ratings(self):
        def prepare():
            try:
                bench.prepare(self.trials, self.out)
                return "created"
            except FileExistsError:
                return "protected"

        with ThreadPoolExecutor(max_workers=2) as workers:
            results = list(workers.map(lambda _: prepare(), range(2)))
        self.assertEqual(sorted(results), ["created", "protected"])
        self.rate()
        self.assertEqual(prepare(), "protected")
        self.assertEqual(bench.score(self.out)["adaptive"]["acceptance_pct"], 100)


if __name__ == "__main__":
    unittest.main()
