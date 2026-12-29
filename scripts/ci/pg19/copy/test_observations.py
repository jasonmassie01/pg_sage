"""Evidence checks on synthetic records only. No server or shared state."""
import copy
import json
import unittest

from observations import cases, evaluate, parse

RELEASE = "956ad67325442f3e8d7f98cd8a4fb750517a5dbe"
PIN = "a" * 40
ROWS = "d011e825f0a5ca1acfff8b854c3bc89e49c1de3481bd4ee5f552841299ce02fb"
NAME = "escape_string_warning"
PLAIN = ("none", "none", "none")
FAULT = ("routine", NAME, "on")


def healthy():
    old = dict(id="7300000000000000011", version=180007, db="astra_notes", rows=128,
               digest=ROWS, answer=137, temp=0, dat=[], fn=[], mode="on", escape="on",
               parallel="off", mem="4096")
    new = dict(old, id="7300000000000000012", version=190000, escape=None)
    release = dict(pin=RELEASE, cluster=old["id"], version=old["version"],
                   database=old["db"], elapsed_ns=100, rejected=True, brief_rejected=True,
                   check=dict(id="", status="", rows=None, total=0),
                   blockers=dict(items=None), target=0, provider="", method="", checklist_steps=0)
    check = dict(id="U6", status="pass", rows=[], total=0, reason="No incompatible settings.")
    trial = dict(release, pin=PIN, rejected=False, brief_rejected=False,
                 check=check, blockers=dict(items=[], state="known"), target=19,
                 provider="self-managed", method="pg_upgrade", checklist_steps=7)
    return dict(old_id=old["id"], new_id=new["id"], before=old, observed=copy.deepcopy(old),
                fallback=copy.deepcopy(old), target=new, release=release, candidate=trial,
                check_ms=650, copy_ms=2000, check_rc=0, copy_rc=0, check_done=1,
                copy_done=1, check_error="", copy_error="")


def restored_failure():
    data = healthy()
    del data["target"]
    data.update(copy_rc=1, copy_done=0,
                copy_error='ERROR: unrecognized configuration parameter "' + NAME +
                '" Command was: CREATE FUNCTION "public"."measure"() RETURNS integer ' +
                'LANGUAGE "sql" SET "escape_string_warning" TO \'on\' AS $$SELECT 137$$;')
    for k in ("before", "observed", "fallback"):
        data[k]["fn"] = [NAME + "=on"]
    row = {"name": NAME, "setting": "on", "source": "routine",
           "object": "public.measure()", "change": "reset before restore"}
    reason = "Remove " + NAME + " before pg_upgrade."
    data["candidate"]["check"].update(status="block", total=1, rows=[row], reason=reason)
    data["candidate"]["blockers"]["items"] = [dict(check="U6", total=1, reason=reason)]
    return data


def lines(data):
    return "\n".join("OBS " + key + "=" +
                     (json.dumps(val) if isinstance(val, dict) else str(val))
                     for key, val in data.items())


class Measurement(unittest.TestCase):
    def test_cases_are_complete(self):
        for pg in range(14, 19):
            entries = cases(pg)
            self.assertEqual(len(set(entries)), 15)
            self.assertEqual(len(entries), 15)
            self.assertIn(PLAIN, entries)
            self.assertIn(("temp", NAME, "on"), entries)
            self.assertIn(("both", NAME, "on"), entries)
            parallel = "force_parallel_mode" if pg < 16 else "debug_parallel_query"
            for scope in ("routine", "database"):
                self.assertIn((scope, parallel, "on"), entries)
                self.assertIn((scope, "work_mem", "8MB"), entries)
                for name in (NAME, "standard_conforming_strings"):
                    for value in ("on", "off"):
                        self.assertIn((scope, name, value), entries)
        for major in (13, 19):
            with self.assertRaises(ValueError):
                cases(major)

    def test_round_trip(self):
        data = healthy()
        self.assertEqual(parse(lines(data)), data)
        result = evaluate(18, PLAIN, PIN, data)
        self.assertEqual(result["outcome"], "copied")
        self.assertEqual(result["candidate"], "pass")
        self.assertEqual(result["precheck"], "compatible")
        self.assertEqual(result["issues"], [])
        self.assertTrue(result["fallback"])

    def test_precheck_miss(self):
        data = restored_failure()
        self.assertEqual(parse(lines(data)), data)
        result = evaluate(18, FAULT, PIN, data)
        self.assertEqual(result["outcome"], "restore_refused")
        self.assertEqual(result["precheck"], "compatible")
        self.assertEqual(result["candidate"], "block")
        self.assertEqual(result["issues"], [])
        self.assertTrue(result["fallback"])

    def test_missed_restore(self):
        data = restored_failure()
        data["candidate"] = healthy()["candidate"]
        result = evaluate(18, FAULT, PIN, data)
        self.assertIn("missed_restore", result["issues"])

    def test_unknown_is_not_success(self):
        data = healthy()
        data["candidate"]["check"].update(status="unknown", incomplete=True)
        data["candidate"]["blockers"]["unknown_checks"] = ["U6"]
        result = evaluate(18, PLAIN, PIN, data)
        self.assertEqual(result["candidate"], "unknown")
        self.assertTrue(result["uncertain"])
        self.assertNotIn("false_block", result["issues"])

    def test_false_block_survives(self):
        data = healthy()
        data["candidate"] = restored_failure()["candidate"]
        result = evaluate(18, PLAIN, PIN, data)
        self.assertIn("false_block", result["issues"])

    def test_temporary_only(self):
        data = healthy()
        trial = data["candidate"]
        data["temporary"] = dict(owner_pid=21, reader_pid=32,
                                 own=copy.deepcopy(trial), other=copy.deepcopy(trial))
        case = ("temp", NAME, "on")
        self.assertEqual(evaluate(18, case, PIN, data)["issues"], [])
        data["temporary"]["other"] = restored_failure()["candidate"]
        self.assertIn("transient_risk", evaluate(18, case, PIN, data)["issues"])
        data["temporary"]["owner_pid"] = 32
        with self.assertRaises(ValueError):
            evaluate(18, case, PIN, data)

    def test_truncated_or_repeated_facts(self):
        text = lines(healthy())
        for bad in ("", "OBS abc", "OBS target={", "OBS copy_rc=", "not an observation",
                    text + "\nOBS copy_done=1", text + "\nOBS extra=something"):
            with self.assertRaises(ValueError):
                parse(bad)
        for key in ("old_id", "before", "target", "observed", "fallback", "candidate",
                    "release", "copy_done", "check_ms", "check_error", "copy_rc"):
            data = healthy()
            del data[key]
            with self.assertRaises(ValueError):
                evaluate(18, PLAIN, PIN, data)

    def test_scope_and_data_truth(self):
        for event, prop, value in (
            ("release", "version", 170000), ("release", "brief_rejected", False),
            ("candidate", "pin", RELEASE), ("candidate", "cluster", "0"),
            ("candidate", "target", 18), ("candidate", "checklist_steps", 0),
            ("observed", "answer", 99), ("before", "rows", 125),
            ("observed", "digest", "bad"), ("target", "id", "0"),
            ("target", "version", 180005), ("target", "db", "postgres"),
            ("fallback", "fn", [NAME + "=on"]), ("fallback", "temp", 1),
        ):
            data = healthy()
            data[event][prop] = value
            with self.assertRaises(ValueError, msg=f"{event} {prop} {value}"):
                evaluate(18, PLAIN, PIN, data)

    def test_phase_diagnostics(self):
        for key, bad in (("copy_ms", -1), ("copy_done", 1), ("check_done", 0),
                         ("copy_error", ""), ("copy_error", "could not open file"),
                         ("copy_error", "ERROR: unrelated setting " + NAME),
                         ("copy_rc", 124), ("copy_rc", 137)):
            data = restored_failure()
            data[key] = bad
            with self.assertRaises(ValueError, msg=f"{key} {bad}"):
                evaluate(18, FAULT, PIN, data)

    def test_lost_setting(self):
        data = healthy()
        for key in ("before", "observed", "fallback"):
            data[key].update(dat=["work_mem=8MB"], mem="8192")
        case = ("database", "work_mem", "8MB")
        result = evaluate(18, case, PIN, data)
        self.assertIn("transfer_changed", result["issues"])
        data["target"].update(dat=["work_mem=8MB"], mem="8192")
        self.assertEqual(evaluate(18, case, PIN, data)["issues"], [])

    def test_effective_value_survives(self):
        for name, field in (("debug_parallel_query", "parallel"),
                            ("standard_conforming_strings", "mode")):
            data = healthy()
            for k in ("before", "observed", "fallback", "target"):
                data[k]["dat"] = [name + "=on"]
                data[k][field] = "on"
            case = ("database", name, "on")
            self.assertEqual(evaluate(18, case, PIN, data)["issues"], [])
            data["target"][field] = "off"
            self.assertIn("transfer_changed", evaluate(18, case, PIN, data)["issues"])

    def test_unrelated_error_in_same_command(self):
        data = restored_failure()
        data["copy_error"] = ('ERROR: unrecognized configuration parameter "other"' +
                              ' Command was: CREATE FUNCTION public.measure() SET ' + NAME)
        with self.assertRaises(ValueError):
            evaluate(18, FAULT, PIN, data)

    def test_wrong_restore_operation(self):
        data = restored_failure()
        data["copy_error"] = ('ERROR: unrecognized configuration parameter "' + NAME +
                              '" Command was: CREATE FUNCTION public.different()')
        with self.assertRaises(ValueError):
            evaluate(18, FAULT, PIN, data)

    def test_duplicate_json_fields(self):
        with self.assertRaises(ValueError):
            parse(lines(healthy()).replace('"rows": 128,', '"rows": 127, "rows": 128,'))

    def test_source_mutated_between_plans(self):
        data = healthy()
        data["observed"]["mem"] = "0"
        with self.assertRaises(ValueError):
            evaluate(18, PLAIN, PIN, data)

    def test_invalid_timing_type(self):
        data = healthy()
        data["release"]["elapsed_ns"] = True
        with self.assertRaises(ValueError):
            evaluate(18, PLAIN, PIN, data)

    def test_clean_step_does_not_prove_all_risks_absent(self):
        data = healthy()
        data["candidate"]["check"].update(incomplete=True)
        result = evaluate(18, PLAIN, PIN, data)
        self.assertTrue(result["uncertain"])
        self.assertIn("brief_disagrees", result["issues"])

    def test_logically_impossible_positive(self):
        data = restored_failure()
        data["candidate"]["check"]["status"] = "pass"
        result = evaluate(18, FAULT, PIN, data)
        self.assertIn("missed_restore", result["issues"])
        self.assertIn("wrong_setting_evidence", result["issues"])

    def test_identity_and_brief_matter(self):
        data = restored_failure()
        data["candidate"]["check"]["rows"][0]["object"] = "public.other()"
        data["candidate"]["blockers"]["items"] = []
        issues = evaluate(18, FAULT, PIN, data)["issues"]
        self.assertIn("wrong_setting_evidence", issues)
        self.assertIn("brief_disagrees", issues)


if __name__ == "__main__":
    unittest.main()
