"""Check a synthetic fixed-scope review without deciding it."""
import http.client
import json
import re
import time


class DemoError(RuntimeError):
    """Messages safe to print. Never print nested exception text, responses or logs."""


def require(ok, reason):
    if not ok:
        raise DemoError(reason)


def request(port, path, *, cookie="", body=None):
    conn = http.client.HTTPConnection("127.0.0.1", port, timeout=10)
    try:
        headers = {"Content-Type": "application/json"}
        if cookie:
            headers["Cookie"] = cookie
        conn.request("GET" if body is None else "POST", path, body, headers)
        reply = conn.getresponse()
        session = (reply.getheader("Set-Cookie") or "").split(";", 1)[0]
        return reply.status, session, reply.read(2_000_000)
    finally:
        conn.close()


def wait_for(test, seconds, failure, *, interval=3):
    deadline = time.monotonic() + seconds
    while time.monotonic() < deadline:
        try:
            result = test()
            if result:
                return result
        except (OSError, http.client.HTTPException):
            pass  # Retry interrupted startup requests only within the deadline.
        time.sleep(interval)
    raise DemoError(failure)


def pending_plan(body):
    try:
        response = json.loads(body)
        run = response.get("investigation")
        if run is None:
            return False
        require(run["state"] not in ("failed", "cancelled", "expired", "inconclusive"),
                "The investigation did not reach an eligible result.")
        link = run.get("plan")
        if link is None:
            return False
        pilot = run["discovery"]["pilot"]
        require(run["state"] == "concluded" and link["status"] == "proposed"
                and type(link["plan_id"]) is int and link["plan_id"] == 1
                and link["step_state"] == "pending" and link["expired"] is False
                and link.get("action_id") is None and link.get("queue_id") is None,
                "Expected one pending, undecided plan.")
        require(pilot["database"] == "orders" and pilot["query_id"] == "-9223372036854775807"
                and pilot["proposal"]["target"] == "public.pilot_ops"
                and re.fullmatch(r"[0-9a-f]{64}", link["plan_hash"])
                and re.fullmatch(r"[0-9a-f]{64}", pilot["revision"])
                and link["revision"] == pilot["revision"], "Wrong or unbound proposal.")
        return True
    except (ValueError, KeyError, AttributeError, TypeError):
        raise DemoError("Malformed local review response.") from None


def check_idle(query):
    idle = query("""SELECT count(*)=1 AND bool_and(id=1 AND status='proposed')
 AND NOT EXISTS(SELECT FROM sage.review_view)
 AND NOT EXISTS(SELECT FROM sage.plan_approval)
 AND NOT EXISTS(SELECT FROM sage.action_queue)
 AND NOT EXISTS(SELECT FROM sage.action_log)
 AND NOT EXISTS(SELECT FROM sage.execution_attempt)
 AND to_regclass('public.pilot_ops_region') IS NULL
 AND EXISTS(SELECT FROM sage.review_trigger WHERE database_name='orders'
  AND dedupe_key='demo_27' AND state='consumed')
 FROM sage.plan""")
    require(idle == "t", "A human decision must be the next step. Review fixture refused.")


def verify_review(port, email, password, query):
    def login():
        body = json.dumps({"email": email, "password": password})
        code, session, _ = request(port, "/api/v1/auth/login", body=body)
        if code in (502, 503, 504):
            return None
        require(code == 200 and session, "The local test admin could not sign in.")
        return session

    cookie = wait_for(login, 60, "The local test admin could not reach the dashboard.")

    def pending():
        endpoint = "/api/v1/databases/orders/review/grade"
        status, _, body = request(port, endpoint, cookie=cookie)
        if status in (502, 503, 504):
            return False
        require(status == 200, "The scoped Review endpoint is unavailable.")
        return pending_plan(body)

    # The scheduler and operator share the same local address. Leave room in
    # the one-minute API window for immediate navigation through the dashboard.
    wait_for(pending, 420, "No pending plan before the local smoke deadline.", interval=10)
    check_idle(query)
