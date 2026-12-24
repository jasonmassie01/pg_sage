"""Missing observations cannot support an I/O comparison or a trend claim."""

import json
import unittest

import reviewbench as bench


class ReviewIOTest(unittest.TestCase):
    def trial(self):
        rows = [{"calls": 10, "execution_ms": 20, "shared_blks_read": 7, "temp_blks_written": 0},
                {"calls": 10, "execution_ms": 30, "shared_blks_read": 0, "temp_blks_written": 12}]
        for i, row in enumerate(rows):
            row.update(query_id="42", hour=f"2026-11-01T1{i}:00:00Z")
        return {
            "Analysis": {}, "Decision": {}, "Waiting": False, "Mode": "adaptive",
            "Facts": {"observations": {"hourly": rows}}, "IOOrigin": "replay_only",
            "Discovery": {
                "query_id": "42", "calls": 10, "prior_calls": 10, "prior_exec_ms": 20,
                "recent_exec_ms": 30, "prior_pairs": 2, "recent_pairs": 2, "ratio": 1.5,
                "from": "2026-11-01T10:00:00Z", "to": "2026-11-01T12:00:00Z",
                "contrast": {"plan": "unknown", "prior_shared_reads": 7, "recent_shared_reads": 0,
                             "prior_temp_blocks_written": 0, "recent_temp_blocks_written": 12},
            },
        }

    def test_legacy_reference_never_infers_zero(self):
        trial = self.trial()
        for change in (None, False, "0", -1, 4):
            with self.subTest(change=change):
                trial["Facts"]["observations"]["hourly"][1]["shared_blks_read"] = change
                measured = bench._packet(trial)
                contrast = measured["additional_observations"]["contrast"]
                self.assertEqual(contrast, {"plan": "unknown"})
                self.assertIn("unverified", measured["comparison_note"])
        del trial["Facts"]["observations"]["hourly"][1]["shared_blks_read"]
        self.assertIn("unverified", bench._packet(trial)["comparison_note"])

    def test_unrelated_reference_rows_do_not_support_counters(self):
        for changed in ({"query_id": None}, {"query_id": "23"}, {"hour": "bad"},
                        {"hour": "2026-11-01T11:00:00Z"}, {"calls": 15}, {"execution_ms": 19}):
            trial = self.trial()
            trial["Facts"]["observations"]["hourly"][0].update(changed)
            result = bench._packet(trial)
            self.assertIn("unverified", result["comparison_note"])
        trial = self.trial()
        trial["Facts"]["observations"]["hourly"] = []
        self.assertIn("unverified", bench._packet(trial)["comparison_note"])

    def test_current_zero_and_replay_origin(self):
        result = bench._packet(self.trial())
        self.assertEqual(result["additional_observations"]["contrast"]["recent_shared_reads"], 0)
        self.assertIn("replay", result["comparison_note"])
        self.assertIn("unknown", result["comparison_note"])

    def test_separate_checker_facts_from_a_missing_trend(self):
        for mode in ("deterministic", "fixed"):
            result = bench._packet({**self.trial(), "Mode": mode, "Discovery": {}})
            self.assertEqual(result["additional_observations"], {})
            self.assertIn("one workload", result["comparison_note"])
            self.assertIn("reference", result["comparison_note"])
            self.assertNotIn(mode, json.dumps(result))

    def test_synthetic_index_proposal_held_without_mutating_original(self):
        data = self.trial()
        original = {"status": "proposed", "proposal": {"target": "public.pilot_ops"}}
        data["Discovery"]["pilot"] = original
        data["Facts"]["indexes.json"] = {"indexes": [
            {"schema": "public", "table": "pilot_ops", "index": "holdout_idx",
             "definition": "CREATE INDEX holdout_idx ON public.pilot_ops USING btree (region)"}
        ]}
        packet = bench._packet(data)
        self.assertIn("Hold", packet["fixture_notice"])
        self.assertIn("holdout_idx", packet["fixture_notice"])
        self.assertEqual(packet["additional_observations"]["pilot"], original)
        self.assertEqual(packet["decision"], data["Decision"])
        self.assertNotIn("fixture_notice", bench._packet(self.trial()))

    def test_specific_observation_wait_reasons(self):
        data = {**self.trial(), "Waiting": True, "Discovery": {}}
        rows = data["Facts"]["observations"]["hourly"]
        rows[1]["calls"] = 9
        self.assertIn("9 calls", bench._packet(data)["comparison_note"])
        rows[0]["epoch_break"] = True
        self.assertIn("epoch", bench._packet(data)["comparison_note"])
        self.assertNotIn("ratio", bench._packet(data)["additional_observations"])
