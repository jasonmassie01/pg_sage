"""Isolated tests. Fake the HTTP and psql boundaries, never contact a fixture or require secrets."""

import io
import json
import email.message
import urllib.response
import os
from pathlib import Path
import subprocess
import tempfile
import sys
import unittest
from unittest import mock

DIRECTORY = Path(__file__).resolve().parent
if (DIRECTORY / "reviewed_fixture.py").is_file():
    import reviewed_fixture as client


class Wiring(unittest.TestCase):
    def test_functional_no_legacy_calls_or_approval_skip(self):
        source = (DIRECTORY / "run-tests.sh").read_text(encoding="utf-8")
        block = source.split("phase14() {")[1].split("\n}")[0]
        self.assertNotIn('"skip"', block)
        self.assertNotIn("/actions/", block)
        self.assertNotIn('api POST "/resume"', source)
        self.assertIn("reviewed_fixture.py", source)
        self.assertIn("fleet-resume", source)
        self.assertIn("approve", block)
        self.assertNotIn("trying without auth", source)
        self.assertNotIn('echo "  PG:  ${PG_URL}"', source)

    def test_platform_single_target_review(self):
        path = DIRECTORY.parent / "sidecar/tests/integration/test_api.sh"
        source = path.read_text(encoding="utf-8")
        self.assertNotIn('post_check "/resume"', source)
        self.assertNotIn('post_check "/emergency-stop"', source)
        self.assertIn("single-resume", source)
        self.assertIn("reviewed_fixture.py", source)


USER = {"id": 71, "role": "admin", "email": "fixture@example.invalid",
        "must_change_password": False}
STAMP = "2026-12-20T22:04:33.123456789Z"
FLEET = ["testdb", "testdb2"]
SINGLE = ["empty-db"]
BIG = 2**53 + 1


def inventory(names, stopped=False):
    fleet = len(names) > 1 and stopped
    summary = dict(fleet_stopped=fleet, total_databases=len(names), emergency_stopped=stopped,
                   emergency_stopped_count=len(names) if stopped else 0)
    if fleet:
        summary.update(fleet_stopped_by=USER["email"], fleet_stopped_at=STAMP)
    rows = []
    for index, name in enumerate(names):
        row = dict(name=name, database_id=index, registration_key=str(index) * 64,
                   emergency_stopped=stopped, status={"connected": True})
        if stopped:
            row.update(emergency_stopped_by=USER["email"], emergency_stopped_at=STAMP,
                       stop_key=f"stop{index}")
        rows.append(row)
    return dict(summary=summary, databases=rows)


class API:
    def __init__(self, names):
        self.names = names
        self.before, self.held, self.after = [inventory(names, x) for x in (False, True, False)]
        self.stop = dict(status="stopped", stopped=len(names), cancelled_actions=0,
                         cancel_failures=0)
        self.me = dict(USER)
        self.resumed = dict(status="resumed", resumed=len(names))
        self.writes = []
        self.calls = []
        self.snapshots = [self.before, self.held, self.after]

    def __call__(self, method, path, body=None, headers=None):
        self.calls.append((method, path))
        endpoint = path.split("?")[0]
        if method == "GET":
            if endpoint == "/auth/me":
                return dict(self.me if self.writes else USER)
            if endpoint == "/databases":
                return self.snapshots.pop(0)
            raise AssertionError(path)
        assert method == "POST"
        self.writes.append((path, body, headers))
        if endpoint == "/emergency-stop":
            return self.stop
        assert endpoint == "/resume"
        if isinstance(self.resumed, Exception):
            raise self.resumed
        return self.resumed


class ReviewedResume(unittest.TestCase):
    def test_fleet_and_single_versioned_exact_review(self):
        for names, suffix in ((FLEET, ""), (SINGLE, "?database=empty-db")):
            api = API(names)
            client.resume(api, names)
            targets = [dict(name=name, database_id=i, registration_key=str(i) * 64,
                            stopped_at=STAMP, stop_key=f"stop{i}")
                       for i, name in enumerate(names)]
            body = dict(user_id=USER["id"], role=USER["role"], targets=targets,
                        scope="all" if names == FLEET else names[0])
            if names == FLEET:
                body["fleet_stopped_at"] = STAMP
            self.assertEqual(api.writes, [
                ("/emergency-stop" + suffix, None, None),
                ("/resume" + suffix, body, {"X-Pg-Sage-Resume": "reviewed-v1"})])
            self.assertEqual(api.calls, [
                ("GET", "/auth/me"), ("GET", "/databases"), ("POST", api.writes[0][0]),
                ("GET", "/auth/me"), ("GET", "/databases"), ("POST", api.writes[1][0]),
                ("GET", "/databases")])

    def test_wrong_initial_scope_or_active_stop_writes_nothing(self):
        for invalid in (inventory(SINGLE), inventory(FLEET, True),
                        inventory(["testdb", "testdb"]), inventory([]), {}):
            api = API(FLEET)
            api.snapshots[0] = invalid
            with self.assertRaises(client.Invalid):
                client.resume(api, FLEET)
            self.assertEqual([], api.writes)
        for invalid in ([], [""], ["all"], ["testdb", "unrelated"], ["a&database=b"]):
            api = API(invalid)
            with self.assertRaises(client.Invalid):
                client.resume(api, invalid)
            self.assertEqual([], api.writes)

    def test_change_or_ambiguous_stop_is_never_released(self):
        for target, key, value in [
                ("stop", "stopped", True), ("stop", "cancel_failures", 1),
                ("stop", "cancelled_actions", 1), ("stop", "status", "ok"),
                ("account", "id", 72), ("account", "role", "viewer"),
                ("account", "must_change_password", True), ("summary", "fleet_stopped", False),
                ("summary", "fleet_stopped_by", "another"), ("summary", "fleet_stopped_at", ""),
                ("db", "emergency_stopped_at", ""), ("db", "stop_key", None),
                ("db", "database_id", True), ("db", "emergency_stopped_by", "someone"),
                ("db", "registration_key", "f" * 64), ("db", "status", {"connected": False}),
                ("db", "emergency_stopped", "true"), ("db", "name", "testdb2")]:
            with self.subTest(key=key):
                api = API(FLEET)
                obj = {"account": api.me, "summary": api.held["summary"],
                       "db": api.held["databases"][0], "stop": api.stop}[target]
                obj[key] = value
                with self.assertRaises(client.Invalid):
                    client.resume(api, FLEET)
                self.assertEqual(["/emergency-stop"], [x[0] for x in api.writes])

    def test_conflict_bad_receipt_and_failed_readback_no_retry(self):
        for fault in ("conflict", "wrong-count", "not-cleared", "replaced", "disconnected"):
            api = API(SINGLE)
            if fault == "conflict":
                api.resumed = client.Invalid("HTTP 409")
            elif fault == "wrong-count":
                api.resumed["resumed"] = True
            elif fault == "not-cleared":
                api.snapshots[2] = inventory(SINGLE, True)
            elif fault == "replaced":
                api.after["databases"][0]["database_id"] += 1
            else:
                api.after["databases"][0]["status"]["connected"] = False
            with self.assertRaises(client.Invalid):
                client.resume(api, SINGLE)
            self.assertEqual(2, len(api.writes))
            self.assertEqual("reviewed-v1", api.writes[1][2]["X-Pg-Sage-Resume"])


SEED = "phase14_012345abcdef"
SQL = f"CREATE INDEX CONCURRENTLY {SEED}_idx ON public.{SEED} (customer_id)"
CLASS = "create_index_concurrently"


class Action:
    def __init__(self):
        row = dict(database_name="testdb", id=BIG, finding_id=24, action_type=CLASS,
                   identity_key=SEED, proposed_sql=SQL, status="pending", action_risk="moderate")
        self.row = row
        self.pending = dict(pending=[dict(row, id=BIG - 1, identity_key="other"), row],
                            errors=[], total=2)
        self.card = dict(database="testdb", queue_id=BIG, status="pending", sql=SQL,
                         finding=dict(id=24, object=SEED, category="phase14"),
                         action_type=CLASS, risk={"tier": "moderate"}, card_hash="a" * 64)
        self.detail = dict(eligible=True, card=self.card)
        self.reply = dict(ok=True, executed=True, status="approved", queue_id=BIG,
                          database="testdb", action_log_id=BIG + 1)
        self.log = dict(database_name="testdb", id=str(BIG + 1), outcome="success",
                        record_kind="executed", finding_id="24", sql_executed=SQL)
        self.posts = []

    def __call__(self, method, path, body=None):
        if method == "GET":
            return {"/actions/pending?database=testdb": self.pending,
                    f"/approvals/{BIG}?database=testdb": self.detail,
                    f"/actions/{BIG + 1}?database=testdb": self.log}[path]
        self.posts.append((method, path, body))
        return self.reply

    def run(self):
        client.approve(self, SEED, BIG, 24)


class ReviewedAction(unittest.TestCase):
    def test_exact_seed_and_hash_instead_of_first(self):
        api = Action()
        api.run()
        self.assertEqual(api.posts, [("POST", f"/approvals/{BIG}/approve?database=testdb",
                                      {"card_hash": "a" * 64})])

    def test_missing_ambiguous_or_unverified_target_never_approved(self):
        for field, key, value in [
                ("pending", "pending", []), ("pending", "errors", ["offline"]),
                ("pending", "total", 3), ("row", "identity_key", "random"),
                ("row", "database_name", "other"), ("row", "status", "scheduled"),
                ("row", "proposed_sql", SQL + "; SELECT 1"), ("row", "action_risk", "safe"),
                ("row", "id", BIG + 1), ("row", "finding_id", 27),
                ("detail", "eligible", "false"), ("detail", "eligible", False),
                ("card", "card_hash", ""), ("card", "card_hash", " " * 64),
                ("card", "database", "other"), ("card", "queue_id", BIG - 1),
                ("card", "sql", SQL.lower()), ("card", "risk", {"tier": "other"}),
                ("card", "action_type", "other"), ("card", "finding", dict(id=28)),
                ("card", "status", "approved")]:
            with self.subTest(field=field, key=key):
                api = Action()
                getattr(api, field)[key] = value
                with self.assertRaises(client.Invalid):
                    api.run()
                self.assertEqual([], api.posts)
        api = Action()
        api.pending["pending"][0] = dict(api.row)
        with self.assertRaises(client.Invalid):
            api.run()
        self.assertFalse(api.posts)

    def test_execution_requires_exact_receipt_and_ledger(self):
        for field, key, value in [
                ("reply", "ok", "true"), ("reply", "executed", "false"),
                ("reply", "executed", False), ("reply", "action_log_id", 0),
                ("reply", "status", "scheduled"), ("reply", "status", "executed_but_unrecorded"),
                ("reply", "database", "testdb2"), ("reply", "queue_id", BIG - 1),
                ("log", "before_state", {"covered_by": "existing"}),
                ("log", "record_kind", "queued"), ("log", "finding_id", "25"),
                ("log", "id", "1"), ("log", "database_name", "other"),
                ("log", "sql_executed", SQL + " other"), ("log", "outcome", "failed")]:
            with self.subTest(field=field, key=key):
                api = Action()
                getattr(api, field)[key] = value
                with self.assertRaises(client.Invalid):
                    api.run()
                self.assertEqual(1, len(api.posts))

    def test_seed_one_transaction_scoped_to_local_fixture_without_secrets_in_argv(self):
        local = "postgres://fixture:sentinel@localhost:5433/testdb"
        with mock.patch("subprocess.run") as execute:
            for url in ("", "postgres://remote/testdb", local + "2", local + "?host=remote",
                        "postgres://localhost:5432/testdb"):
                with self.assertRaises(client.Invalid):
                    client.seed(url)
            execute.assert_not_called()
            execute.return_value = subprocess.CompletedProcess([], 0, f"{BIG}|24\n", "")
            name, queue, finding = client.seed(local)
            self.assertEqual((BIG, 24), (queue, finding))
            self.assertRegex(name, r"^phase14_[a-f0-9]{12}$")
            argv = execute.call_args.args[0]
            params = execute.call_args.kwargs
            self.assertNotIn("sentinel", str(argv))
            self.assertIn("ON_ERROR_STOP=1", argv)
            self.assertIn("INSERT INTO sage.action_queue", params["input"])
            self.assertIn("RETURNING id, finding_id", params["input"])
            self.assertIn("BEGIN;", params["input"])
            self.assertIn("COMMIT;", params["input"])
            self.assertNotIn("DROP ", params["input"])
            self.assertNotIn("UPDATE ", params["input"])


class ClientBoundary(unittest.TestCase):
    def test_no_remote_login_or_missing_password(self):
        with tempfile.TemporaryDirectory() as folder, mock.patch.dict(os.environ, clear=True):
            jar = str(Path(folder) / "jar")
            with mock.patch("urllib.request.OpenerDirector.open") as op:
                for url in ("http://localhost:8081/api/v1", "http://outside/api/v1",
                            "http://localhost:8081/api/v1#fragment"):
                    with self.assertRaises(client.Invalid):
                        client.login(url, jar)
                op.assert_not_called()

    def test_http_status_and_invalid_payload_are_not_receipts(self):
        with tempfile.TemporaryDirectory() as folder:
            jar = str(Path(folder) / "jar")
            with mock.patch("urllib.request.OpenerDirector.open") as op:
                res = op.return_value.__enter__.return_value
                api = client.Session("http://localhost:8081/api/v1", jar)
                for status, body in [(302, b"{}"), (409, b"{}"), (200, b"null"), (200, b""),
                                     (200, b"[]"), (200, b'{"ok":true,"ok":false}')]:
                    res.status = status
                    res.read.return_value = body
                    with self.assertRaises(client.Invalid):
                        api("GET", "/auth/me")
                res.read.return_value = json.dumps(USER).encode()
                self.assertEqual(USER, api("GET", "/auth/me"))


    def test_actual_cookie_jar_and_reviewed_cli_without_network(self):
        events = []

        def respond(transport, connection, request, **kwargs):
            headers = email.message.Message()
            path = request.selector.replace("/api/v1", "")
            events.append(path)
            if path == "/auth/login":
                self.assertEqual("sentinel", json.loads(request.data)["password"])
                headers.add_header("Set-Cookie", "sage_session=fake; HttpOnly; Path=/")
                payload = USER
            else:
                self.assertEqual("sage_session=fake", request.get_header("Cookie"))
                if path == "/auth/me":
                    payload = USER
                elif path == "/databases":
                    held = len(events) == 8
                    payload = inventory(SINGLE, held)
                elif path.startswith("/emergency-stop"):
                    payload = dict(status="stopped", stopped=1, cancel_failures=0,
                                   cancelled_actions=0)
                else:
                    self.assertEqual("/resume?database=empty-db", path)
                    self.assertEqual("reviewed-v1", request.get_header("X-pg-sage-resume"))
                    self.assertEqual(STAMP, json.loads(request.data)["targets"][0]["stopped_at"])
                    payload = dict(status="resumed", resumed=1)
            data = io.BytesIO(json.dumps(payload).encode())
            result = urllib.response.addinfourl(data, headers, request.full_url, 200)
            result.msg = "OK"
            return result

        env = dict(API_URL="http://127.0.0.1:8081/api/v1", SAGE_PG_DATABASE=SINGLE[0],
                   PG_SAGE_ADMIN_EMAIL=USER["email"], PG_SAGE_ADMIN_PASS="sentinel")
        with tempfile.TemporaryDirectory() as folder, mock.patch.dict(os.environ, env):
            jar = str(Path(folder) / "jar")
            with mock.patch("urllib.request.AbstractHTTPHandler.do_open", respond):
                for operation in ("single-login", "single-resume"):
                    with mock.patch.object(sys, "argv", ["fixture", operation, jar]):
                        client.main()
            self.assertEqual(10, len(events))
            self.assertEqual("/emergency-stop?database=empty-db", events[5])
            self.assertEqual("/databases", events[-1])
            self.assertNotIn("sentinel", Path(jar).read_text(encoding="utf-8"))


# Execute both real Bash entry points with fake commands. Never run Docker, SQL or HTTP.
WRAPPERS = r"""
python3() {
  [[ -f "$1" && -f "$3" ]] || exit 98
  echo "operation=$2" >&2
  if [[ "$2" == executor ]]; then echo reviewed; fi
  [[ "$2" != "$FAIL_OP" ]]
}
curl() {
  if [[ "$*" == *"/metrics"* && "$*" != *"/api/v1/metrics"* ]]; then
    [[ "$*" == *"http://127.0.0.1:9188/metrics"* ]] || exit 99
    if [[ "$FAIL_OP" == help ]]; then echo "# HELP pg_sage_info test"; return; fi
    echo 'pg_sage_info{version="test",mode="fleet"} 1'
    echo 'pg_sage_connection_up 1'
    echo 'pg_sage_findings_open{database="testdb",severity="info"} 0'
    if [[ "$FAIL_OP" != missing ]]; then
      echo 'pg_sage_collector_last_success_timestamp_seconds{database="testdb"} 17000'
    fi
    return
  fi
  [[ " $* " == *" --cookie "* ]] || exit 99
  printf '%s\n200\n' '{"findings":[{"id":"9"}],"snapshot":{},"mode":"standalone"}'
}
psql() { exit 99; }
jq() { exit 99; }
bash() { exit 99; }
sleep() { :; }
docker() { exit 99; }
if [[ "$PHASE" == only-summary ]]; then
  source <(sed '/^# Run with trap/,$d' "$0")
  check "isolated" "Fixture deliberately incomplete" "skip" "synthetic"
  summary
else
  source "$0" "$PHASE"
fi
"""


class BashBehavior(unittest.TestCase):
    def run_script(self, path, fail_op, phase="phase14"):
        bash = "bash"
        if os.name == "nt":
            bash = Path(os.environ["ProgramFiles"]) / "Git/bin/bash.exe"
        env = {"FAIL_OP": fail_op, "SAGE_PG_DATABASE": SINGLE[0], "PG_URL": "sentinel",
               "PHASE": phase}
        env.update({k: os.environ[k] for k in ("PATH", "SystemRoot", "TEMP") if k in os.environ})
        command = [bash, "--noprofile", "--norc", "-c", WRAPPERS, path.as_posix()]
        result = subprocess.run(command, env=env, timeout=20, text=True, encoding="utf-8",
                                capture_output=True)
        self.assertNotIn("sentinel", result.stdout + result.stderr)
        if phase != "only-summary":
            self.assertNotIn("SKIP", result.stdout)
        return result

    def test_functional_status_and_no_silent_skip(self):
        path = DIRECTORY / "run-tests.sh"
        for fault in ("", "approve", "login"):
            with self.subTest(fault=fault):
                result = self.run_script(path, fault)
                self.assertEqual(int(bool(fault)), result.returncode)
                self.assertIn("operation=login", result.stderr)
                self.assertEqual(fault != "login", "operation=approve" in result.stderr)
                if fault != "login":
                    flag = "FAIL" if fault else "PASS"
                    self.assertIn(f"CHECK-14.2: [{flag}]", result.stdout)

    def test_fleet_review_failure_stops_before_autonomy(self):
        path = DIRECTORY / "run-tests.sh"
        for fault in ("", "fleet-resume", "executor"):
            result = self.run_script(path, fault, "phase3")
            self.assertEqual(int(bool(fault)), result.returncode)
            self.assertIn("operation=fleet-resume", result.stderr)
            self.assertEqual(fault != "fleet-resume", "operation=executor" in result.stderr)
            flag = "FAIL" if fault == "fleet-resume" else "PASS"
            self.assertIn(f"CHECK-3.6: [{flag}]", result.stdout)
            if not fault:
                self.assertIn("reviewed", result.stdout.lower())
                self.assertNotIn("autonomous", result.stdout.lower())
                for check in ("3.1", "3.2", "3.3", "3.4", "3.7"):
                    self.assertIn(f"CHECK-{check}: [PASS]", result.stdout)

    def test_summary_never_reports_incomplete_run_as_successful(self):
        result = self.run_script(DIRECTORY / "run-tests.sh", "", "only-summary")
        self.assertNotEqual(0, result.returncode)
        self.assertIn("INCOMPLETE", result.stdout)
        self.assertNotIn("ALL CHECKS PASSED", result.stdout)

    def test_prometheus_requires_current_numeric_series(self):
        path = DIRECTORY / "run-tests.sh"
        for fault in ("", "help", "missing"):
            result = self.run_script(path, fault, "phase13")
            self.assertEqual(int(bool(fault)), result.returncode)
            self.assertIn("CHECK-13.2", result.stdout)

    def test_platform_single_failure_reflected_in_return_code(self):
        path = DIRECTORY.parent / "sidecar/tests/integration/test_api.sh"
        for fault in ("", "single-resume", "single-login"):
            with self.subTest(fault=fault):
                result = self.run_script(path, fault)
                self.assertEqual(int(bool(fault)), result.returncode)
                self.assertIn("operation=single-login", result.stderr)
                called = "operation=single-resume" in result.stderr
                self.assertEqual(fault != "single-login", called)
