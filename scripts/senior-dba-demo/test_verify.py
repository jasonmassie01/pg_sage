"""Probe smoke-check safeguards without starting Docker, a browser or an API."""
import http.client
import json
import secrets
import unittest
from unittest.mock import Mock, patch

import verify
from verify import DemoError


def ready():
    return {
        "state": "concluded", "run_id": 7,
        "discovery": {"pilot": {
            "revision": "b" * 64, "database": "orders", "query_id": "-9223372036854775807",
            "proposal": {"target": "public.pilot_ops"},
        }},
        "plan": {
            "plan_id": 1, "status": "proposed", "step_state": "pending", "expired": False,
            "plan_hash": "a" * 64, "revision": "b" * 64,
        },
    }


class Verification(unittest.TestCase):
    def setUp(self):
        self.query = Mock(return_value="t")
        self.private = secrets.token_hex(20)
        self.session = secrets.token_hex(16)
        self.login = (200, self.session, b"")

    def verify(self):
        verify.verify_review(8123, "test@example.invalid", self.private, self.query)

    @patch("verify.time.sleep")
    @patch("verify.request")
    def test_startup_leaves_capacity_for_the_operator(self, request, sleep):
        # The browser and the synthetic scheduler check share the local address.
        # Limit the latter to six reads per minute while waiting for real work.
        response = json.dumps({"investigation": ready()}).encode()
        request.side_effect = [self.login] + [(200, "", b"{}")] * 6 + [(200, "", response)]
        self.verify()
        self.assertEqual(request.call_count, 8)
        self.assertEqual(sleep.call_count, 6)
        self.assertTrue(all(10 <= call.args[0] <= 15 for call in sleep.call_args_list))
        self.assertEqual(self.query.call_count, 1)

    @patch("verify.time.sleep")
    @patch("verify.request")
    def test_startup_transients_read_only_then_idle_check(self, request, sleep):
        request.side_effect = [
            OSError("busy"), self.login, (503, "", b""), (200, "", b"{}"),
            (200, "", json.dumps({"investigation": ready()}).encode()),
        ]
        self.verify()
        self.assertGreaterEqual(sleep.call_count, 3)
        self.assertEqual(self.query.call_count, 1)
        sql = self.query.call_args.args[0]
        for expected in ("plan_approval", "action_queue", "action_log", "execution_attempt",
                         "pilot_ops_region", "review_trigger", "demo_27", "consumed"):
            self.assertIn(expected, sql)
        for invocation in request.call_args_list:
            if "body" in invocation.kwargs:
                self.assertEqual(invocation.args[1], "/api/v1/auth/login")
            else:
                self.assertEqual(invocation.args[1], "/api/v1/databases/orders/review/grade")
                self.assertEqual(invocation.kwargs["cookie"], self.session)

    @patch("verify.request")
    def test_malformed_or_unapproved_response(self, request):
        for body in (b"", b"null", b"[]", b'{"investigation":1}',
                     b'{"investigation":{"plan":"bad"}}', b'{"investigation":{"state":"failed"}}'):
            request.side_effect = [self.login, (200, "", body)]
            with self.assertRaises(DemoError):
                self.verify()
        self.query.assert_not_called()

    @patch("verify.request")
    def test_binding_and_status_are_mandatory(self, request):
        for key, value in (("expired", True), ("expired", None), ("step_state", "running"),
                           ("status", "approved"), ("queue_id", 1), ("action_id", 2),
                           ("revision", "c" * 64), ("plan_hash", "bad"), ("plan_id", 0)):
            run = ready()
            run["plan"][key] = value
            request.side_effect = [self.login, (200, "", json.dumps({"investigation": run}))]
            self.assertRaises(DemoError, self.verify)
        for key, value in (("database", "reports"), ("query_id", "-9223372036854775808"),
                           ("proposal", {"target": "wrong"})):
            run = ready()
            run["discovery"]["pilot"][key] = value
            request.side_effect = [self.login, (200, "", json.dumps({"investigation": run}))]
            self.assertRaises(DemoError, self.verify)
        self.query.assert_not_called()

    @patch("verify.request")
    def test_no_idle_receipt_refuses_display(self, request):
        for idle in ("", "f", "unknown"):
            self.query.return_value = idle
            request.side_effect = [self.login, (200, "", json.dumps({"investigation": ready()}))]
            self.assertRaisesRegex(DemoError, "decision", self.verify)

    @patch("verify.request")
    def test_auth_refusal_does_not_retry_or_expose_response(self, request):
        for status in (401, 403, 200):
            request.return_value = status, "", self.private.encode()
            with self.assertRaises(DemoError) as raised:
                self.verify()
            self.assertNotIn(self.private, str(raised.exception))
            request.assert_called_once()
            request.reset_mock()

    @patch("verify.time.sleep")
    @patch("verify.time.monotonic", side_effect=[1, 1, 4])
    def test_timeout_is_bounded(self, _, sleep):
        failing = Mock(side_effect=http.client.HTTPException(self.private))
        with self.assertRaisesRegex(DemoError, "^deadline$"):
            verify.wait_for(failing, 3, "deadline")
        failing.assert_called_once()
        sleep.assert_called_once()

    @patch("verify.http.client.HTTPConnection")
    def test_session_attributes_do_not_enter_followup_cookie(self, factory):
        conn = factory.return_value
        response = conn.getresponse.return_value
        response.getheader.return_value = "session=synthetic; HttpOnly; Secure"
        response.status = 200
        response.read.return_value = b"{}"
        status, session, body = verify.request(8080, "/ready", cookie="session=test")
        self.assertEqual((status, session, body), (200, "session=synthetic", b"{}"))
        args = conn.request.call_args.args
        self.assertEqual((args[0], args[3]["Cookie"]), ("GET", "session=test"))
        response.read.assert_called_once_with(2_000_000)
        conn.close.assert_called_once()

    @patch("verify.http.client.HTTPConnection")
    def test_http_target_is_loopback_and_connection_closed(self, factory):
        conn = factory.return_value
        conn.getresponse.side_effect = http.client.HTTPException("failed")
        self.assertRaises(http.client.HTTPException, verify.request, 9981, "/ready")
        self.assertEqual(factory.call_args.args, ("127.0.0.1", 9981))
        conn.close.assert_called_once()
