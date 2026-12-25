"""Only synthetic SQL and HTTP boundaries. Never change a real executor or database."""

import json
from pathlib import Path
import unittest
from unittest import mock

from test_reviewed_fixture import API, Action, BIG, FLEET, USER, inventory
import reviewed_fixture as client

if (Path(__file__).parent / "executor_fixture.py").is_file():
    import executor_fixture as executor


NAME = "phase3_012345abcdef"
BASE = dict(unused=True, first=True, second=True, fk=False, tip=84, logs=[])
END = dict(unused=False, first=True, second=False, fk=True, tip=87, logs=[])
AUTO = [
    'DROP INDEX CONCURRENTLY "public"."idx_orders_region";',
    'DROP INDEX CONCURRENTLY "public"."idx_orders_status_dup";',
    'CREATE INDEX CONCURRENTLY ON "public"."orders" ("customer_id");',
]


class Session:
    def __init__(self, read_only=True):
        self.global_cfg = dict(mode="fleet", active_generation=3, desired_generation=3)
        if read_only:
            self.global_cfg["read_only"] = True
        self.settings = {"execution_mode": {"value": "auto"},
                         "trust.level": {"value": "autonomous"}}
        self.actions = []
        self.scopes = inventory(FLEET)
        self.scopes["databases"][0]["database_id"] = 8
        self.write_denied = 503

    def __call__(self, method, path, body=None):
        if method == "GET":
            if path == "/config/databases/8":
                return dict(database_id=8, config=self.settings, desired_generation=2,
                            active_generation=2)
            return {"/config/global": self.global_cfg, "/databases": self.scopes,
                    "/auth/me": USER}[path]
        self.actions.append((method, path, body))
        if self.write_denied:
            raise client.Refused(self.write_denied)
        return {}


class StopGuard(unittest.TestCase):
    def test_distinguish_historical_actions_from_new_work_for_both_databases(self):
        for rows in (["84|11", "7|20", "84|12", "7|21"],
                     ["84|11", "7|20", "84|12", "8|21"],
                     ["84|11", "7|20", "84|11", "7|21"], ["invalid"]):
            with mock.patch.object(client, "fixture_sql", side_effect=rows) as sql, \
                 mock.patch("time.sleep"):
                api = API(FLEET)
                api.snapshots.insert(2, inventory(FLEET, True))

                def guard():
                    executor.watch("first", "second")
                if rows[-1] == "7|21" and rows[2] == "84|12":
                    client.resume(api, FLEET, guard)
                    self.assertEqual(2, len(api.writes))
                    self.assertEqual(["first", "second"] * 2,
                                     [call.args[0] for call in sql.call_args_list])
                    self.assertIn("sage.snapshots", sql.call_args.args[1])
                else:
                    with self.assertRaises(client.Invalid):
                        client.resume(api, FLEET, guard)
                    self.assertEqual(1, len(api.writes))

    def test_unavailable_monitoring_sources_block_stop_before_any_api_writes(self):
        api = API(FLEET)
        with mock.patch.object(client, "fixture_sql", side_effect=["1", ""]) as sql:
            with self.assertRaises(client.Invalid):
                executor.stop_cycle(api, "first", "second")
            self.assertFalse(api.writes)
            self.assertEqual(["first", "second"], [c.args[0] for c in sql.call_args_list])

    def test_real_stop_sequence_checks_both_readers_before_write(self):
        api = API(FLEET)
        api.snapshots.insert(2, inventory(FLEET, True))
        replies = ["1", "1", "1|2", "1|5", "1|4", "1|6"]
        with mock.patch.object(client, "fixture_sql", side_effect=replies) as sql, \
             mock.patch("time.sleep"):
            executor.stop_cycle(api, "first", "second")
            self.assertEqual(["/emergency-stop", "/resume"], [item[0] for item in api.writes])
            self.assertEqual(6, sql.call_count)
            self.assertEqual(0, len(api.snapshots))

    def test_changed_stop_while_checking_monitoring_refreshes_without_release(self):
        api = API(FLEET)
        changed = inventory(FLEET, True)
        changed["databases"][0]["stop_key"] = "replacement"
        api.snapshots.insert(2, changed)
        with self.assertRaises(client.Invalid):
            client.resume(api, FLEET, lambda: None)
        self.assertEqual(["/emergency-stop"], [item[0] for item in api.writes])


class ExecutorProof(unittest.TestCase):
    def test_read_only_keeps_trust_and_uses_three_exact_reviews(self):
        api = Session()
        stages = [BASE, dict(BASE, unused=False), dict(END, fk=False), END]
        with mock.patch.object(executor, "prepare", return_value=NAME), \
             mock.patch.object(executor, "state", side_effect=stages), \
             mock.patch.object(executor, "queue", return_value=(BIG, 24)), \
             mock.patch.object(client, "approve") as approve:
            self.assertEqual("reviewed", executor.check(api, "fixture"))
            self.assertEqual([NAME + "_unused", NAME + "_second", NAME],
                             [call.args[1] for call in approve.call_args_list])
            self.assertEqual([("PUT", "/config", {"expected_generation": 3})], api.actions)

    def test_read_only_refuses_missing_baseline_or_unconfirmed_effect(self):
        for stages in ([dict(BASE, unused=False)], [dict(BASE, fk=True)],
                       [BASE, BASE], [BASE, dict(BASE, unused=False), dict(END, first=False)]):
            api = Session()
            with mock.patch.object(executor, "prepare", return_value=NAME), \
                 mock.patch.object(executor, "state", side_effect=stages), \
                 mock.patch.object(executor, "queue", return_value=(BIG, 24)), \
                 mock.patch.object(client, "approve") as approve:
                with self.assertRaises(client.Invalid):
                    executor.check(api, "fixture")
                self.assertEqual(len(stages) - 1, approve.call_count)

    def test_no_write_to_ineligible_target_or_masked_configuration(self):
        for fault in ("unexpected-write", "wrong-code", "generation", "inactive", "foreign"):
            api = Session(fault != "inactive")
            if fault == "unexpected-write":
                api.write_denied = 0
            elif fault == "wrong-code":
                api.write_denied = 409
            elif fault == "generation":
                api.global_cfg["active_generation"] = 2
            elif fault == "inactive":
                api.settings["execution_mode"]["value"] = "manual"
            else:
                api.scopes["databases"][1]["name"] = "other"
            with mock.patch.object(client, "fixture_sql") as sql:
                with self.assertRaises(client.Invalid):
                    executor.check(api, "fixture")
                sql.assert_not_called()

    def test_malformed_policy_is_ineligible_without_querying_or_mutating(self):
        for invalid in (None, False, []):
            api = Session(False)
            api.settings["trust.level"] = invalid
            with mock.patch.object(client, "fixture_sql") as sql:
                with self.assertRaises(client.Invalid):
                    executor.check(api, "fixture")
                sql.assert_not_called()
                self.assertFalse(api.actions)

    def test_automatic_requires_new_matching_log_and_catalog_changes(self):
        for after in (dict(END, logs=AUTO), dict(END, logs=AUTO[:2]),
                      dict(END, logs=AUTO, fk=False), dict(END, logs=AUTO, first=False)):
            api = Session(False)
            with mock.patch.object(executor, "state", side_effect=[BASE, after]) as state, \
                 mock.patch.object(client, "approve") as approve, mock.patch("time.sleep"):
                if after == dict(END, logs=AUTO):
                    self.assertEqual("automatic", executor.check(api, "fixture", attempts=1))
                else:
                    with self.assertRaises(client.Invalid):
                        executor.check(api, "fixture", attempts=1)
                self.assertEqual(84, state.call_args.args[-1])
                self.assertFalse(api.actions)
                approve.assert_not_called()

    def test_catalog_and_seed_queries_require_real_prior_and_post_conditions(self):
        staged = ["", json.dumps(BASE), f"{BIG}|24"]
        with mock.patch.object(client, "fixture_sql", side_effect=staged) as sql:
            name = executor.prepare("fixture")
            self.assertRegex(name, "^phase3_[0-9a-f]{12}$")
            self.assertEqual(BASE, executor.state("fixture", name, 0))
            self.assertEqual((BIG, 24), executor.queue("fixture", name + "_unused"))
            ddl, proof, queue = [call.args[1] for call in sql.call_args_list]
            self.assertIn("REFERENCES public.customers", ddl)
            self.assertNotIn("DROP INDEX", ddl)
            for token in ("approved_by IS NULL", "indisvalid", "action_log_id", "outcome"):
                self.assertIn(token, proof)
            self.assertIn("INSERT INTO sage.action_queue", queue)
            self.assertNotIn("UPDATE ", queue)

    def test_wrong_column_or_invalid_index_is_not_a_successful_drop(self):
        malformed = json.dumps(dict(END, first=None))
        with mock.patch.object(client, "fixture_sql", return_value=malformed):
            with self.assertRaises(client.Invalid):
                executor.state("fixture", NAME, 84)

    def test_issued_reviewed_drop_uses_the_matching_hash_and_finding(self):
        api = Action()
        identity = NAME + "_unused"
        sql = f"DROP INDEX CONCURRENTLY public.{identity}"
        api.row.update(identity_key=identity, action_type="drop_unused_index", proposed_sql=sql)
        api.card.update(sql=sql, action_type="drop_unused_index",
                        finding=dict(id=24, object=identity, category="phase3"))
        api.log.update(sql_executed=sql)
        client.approve(api, identity, BIG, 24)
        self.assertEqual(api.posts[0][2], {"card_hash": "a" * 64})
        api.card["sql"] = sql + "_other"
        with self.assertRaises(client.Invalid):
            client.approve(api, identity, BIG, 24)
        self.assertEqual(1, len(api.posts))
