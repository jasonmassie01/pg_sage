"""Reviewed writes for the disposable Bash fixtures. Python 3.11+ stdlib, psql for approve.

Use login with PG_SAGE_ADMIN_EMAIL and PG_SAGE_ADMIN_PASS for an already provisioned account.
The shell owns the temporary cookie jar. Resume never retries or releases an uncertain stop.
"""

import argparse
import datetime
import http.client
import http.cookiejar
import json
import os
import re
import secrets
import subprocess
import sys
import urllib.error
import urllib.parse
import urllib.request


FLEET = ["testdb", "testdb2"]
ACTION = "create_index_concurrently"


class Invalid(Exception):
    """Safe to print. Never include response bodies, credentials, URLs or subprocess output."""


class Refused(Invalid):
    def __init__(self, status):
        self.status = status
        super().__init__(f"Fixture API returned HTTP {status}. Review before retry.")


def require(valid, message):
    if not valid:
        raise Invalid(message)


def integer(value, minimum=1):
    return type(value) is int and minimum <= value < 2**63


def opaque(value):
    return isinstance(value, str) and bool(value) and value == value.strip()


def object_fields(pairs):
    result = dict(pairs)
    require(len(pairs) == len(result), "Ambiguous JSON fields")
    return result


def local_url(text):
    parsed = urllib.parse.urlsplit(text)
    require(parsed.scheme in ("http", "https") and parsed.port
            and parsed.netloc in (f"127.0.0.1:{parsed.port}", f"localhost:{parsed.port}",
                                  f"[::1]:{parsed.port}")
            and parsed.path == "/api/v1" and not parsed.query and not parsed.fragment,
            "Use a loopback fixture API with explicit port and /api/v1")
    return text


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        raise Invalid("Unexpected redirect from fixture API")


class Session:
    def __init__(self, url, jar):
        self.url = local_url(url)
        self.cookies = http.cookiejar.MozillaCookieJar(jar)
        self.http = urllib.request.build_opener(
            urllib.request.ProxyHandler({}), NoRedirect(),
            urllib.request.HTTPCookieProcessor(self.cookies))

    def __call__(self, method, path, body=None, headers=None):
        data = None if body is None else json.dumps(body).encode()
        request = urllib.request.Request(self.url + path, data=data, method=method,
                                         headers={"Content-Type": "application/json",
                                                  **(headers or {})})
        try:
            with self.http.open(request, timeout=45) as response:
                require(response.status == 200, "Fixture API did not return 200")
                value = json.loads(response.read(), object_pairs_hook=object_fields)
        except urllib.error.HTTPError as exc:
            raise Refused(exc.code) from None
        except (OSError, http.client.HTTPException, ValueError, RecursionError):
            raise Invalid("Missing or unreadable API response. Review before retry.") from None
        require(type(value) is dict, "Expected a JSON object from the fixture API")
        return value


def account(api):
    user = api("GET", "/auth/me")
    require(integer(user.get("id")) and user.get("role") == "admin"
            and user.get("must_change_password") is False and opaque(user.get("email")),
            "Expected the provisioned, active fixture administrator")
    return user["id"], user["role"], user["email"]


def login(url, jar, names=FLEET):
    api = Session(url, jar)
    email = os.environ.get("PG_SAGE_ADMIN_EMAIL", "admin@pg-sage.local")
    password = os.environ.get("PG_SAGE_ADMIN_PASS")
    require(opaque(email) and password and password.strip(),
            "Set PG_SAGE_ADMIN_PASS and PG_SAGE_ADMIN_EMAIL for an existing fixture account")
    api("POST", "/auth/login", {"email": email, "password": password})
    require(any(x.name == "sage_session" and x.value for x in api.cookies)
            and account(api)[2] == email, "Fixture login could not confirm the session")
    inventory(api, names)
    api.cookies.save(ignore_discard=True)


def timestamp(value):
    require(opaque(value), "Expected an exact stop timestamp")
    try:
        parsed = datetime.datetime.fromisoformat(value.replace("Z", "+00:00"))
    except ValueError:
        raise Invalid("Invalid stop timestamp") from None
    require(parsed.tzinfo is not None, "Missing stop timestamp offset")
    return value  # Retain all digits, including PostgreSQL microseconds and Go nanoseconds.


def inventory(api, names, owner=None):
    require(names == FLEET or (len(names) == 1 and names[0] != "all"
            and re.fullmatch(r"[A-Za-z0-9_.-]{1,63}", names[0])), "Unexpected fixture scope")
    snapshot = api("GET", "/databases")
    summary, rows = snapshot.get("summary"), snapshot.get("databases")
    stopped = owner is not None
    fleet = stopped and names == FLEET
    require(type(summary) is dict and type(rows) is list and len(rows) == len(names)
            and integer(summary.get("total_databases"))
            and summary["total_databases"] == len(names)
            and summary.get("fleet_stopped") is fleet
            and summary.get("emergency_stopped") is stopped
            and integer(summary.get("emergency_stopped_count"), 0)
            and summary["emergency_stopped_count"] == (len(names) if stopped else 0),
            "Unexpected inventory, active stop or incomplete scope")
    members = {}
    for row in rows:
        require(type(row) is dict and row.get("name") in names and row["name"] not in members
                and integer(row.get("database_id"), 0) and opaque(row.get("registration_key"))
                and row.get("emergency_stopped") is stopped and type(row.get("status")) is dict
                and row["status"].get("connected") is True,
                "Expected the exact connected fixture registration and stop state")
        members[row["name"]] = row
    targets = []
    for name in names:
        row = members[name]
        target = {key: row[key] for key in ("name", "database_id", "registration_key")}
        if stopped:
            require(row.get("emergency_stopped_by") == owner and opaque(row.get("stop_key")),
                    "Unexpected stop owner or missing stop version")
            target.update(stop_key=row["stop_key"],
                          stopped_at=timestamp(row.get("emergency_stopped_at")))
        targets.append(target)
    review = {"targets": targets}
    if fleet:
        require(summary.get("fleet_stopped_by") == owner, "Unexpected fleet stop owner")
        review["fleet_stopped_at"] = timestamp(summary.get("fleet_stopped_at"))
    return review


def registrations(review):
    return [(row["database_id"], row["registration_key"]) for row in review["targets"]]


def resume(api, names, while_stopped=None):
    user = account(api)
    original = registrations(inventory(api, names))
    scope = "all" if names == FLEET else names[0]
    suffix = "" if names == FLEET else "?database=" + urllib.parse.quote(scope, safe="")
    stopped = api("POST", "/emergency-stop" + suffix)
    require(stopped.get("status") == "stopped" and integer(stopped.get("stopped"))
            and stopped["stopped"] == len(names)
            and all(integer(stopped.get(key), 0) and stopped[key] == 0
                    for key in ("cancel_failures", "cancelled_actions")),
            "Unexpected stop or cancellation. Inspect the fixture before resuming.")
    require(account(api) == user, "Fixture account changed during stop")
    body = inventory(api, names, owner=user[2])
    require(registrations(body) == original, "Stopped registrations changed")
    if while_stopped:
        while_stopped()
        require(account(api) == user and inventory(api, names, owner=user[2]) == body,
                "Stop changed while checking continued monitoring. Inspect before resuming.")
    body.update(user_id=user[0], role=user[1], scope=scope)
    receipt = api("POST", "/resume" + suffix, body, {"X-Pg-Sage-Resume": "reviewed-v1"})
    require(receipt.get("status") == "resumed" and integer(receipt.get("resumed"))
            and receipt["resumed"] == len(names), "Unconfirmed resume. Inspect the fixture.")
    require(registrations(inventory(api, names)) == original, "Resumed registrations changed")


# This table and its audit trail live for the lifetime of the disposable Compose stack.
# Re-running uses a new identity, never reuses or clears somebody else's proposal.
FIXTURE_GUARD = """
BEGIN;
DO $guard$
BEGIN
  IF current_database() <> 'testdb' OR to_regclass('public.orders') IS NULL
     OR to_regclass('public.partitioned_orders') IS NULL THEN
    RAISE EXCEPTION 'Expected the functional fixture';
  END IF;
END;
$guard$;
"""

QUEUE_SQL = """
WITH finding AS (
  INSERT INTO sage.findings
    (category, severity, title, detail, object_type, object_identifier, recommended_sql)
  VALUES (:'category', 'info', 'Functional approval fixture', '{}', :'kind',
          :'fixture', :'statement') RETURNING id
)
INSERT INTO sage.action_queue
  (finding_id, proposed_sql, action_risk, action_type, identity_key)
SELECT id, :'statement', 'moderate', :'action', :'fixture'
FROM finding RETURNING id, finding_id;
COMMIT;
"""


def statement(fixture):
    if re.fullmatch(r"phase3_[0-9a-f]{12}_(unused|second)", fixture):
        return f"DROP INDEX CONCURRENTLY public.{fixture}"
    require(re.fullmatch(r"phase(14|3)_[0-9a-f]{12}", fixture), "Invalid fixture identifier")
    return f"CREATE INDEX CONCURRENTLY {fixture}_idx ON public.{fixture} (customer_id)"


def action_type(fixture):
    return ACTION if statement(fixture).startswith("CREATE ") else "drop_unused_index"


def fixture_sql(dsn, sql, database="testdb", **params):
    url = urllib.parse.urlsplit(dsn)
    port = {"testdb": 5433, "testdb2": 5434}.get(database)
    require(url.scheme in ("postgres", "postgresql") and url.hostname in ("localhost", "127.0.0.1")
            and port and url.port == port and url.path == "/" + database
            and not url.query and not url.fragment and url.username and url.password,
            "Use the corresponding loopback Compose test database")
    env = {k: os.environ[k] for k in ("PATH", "SystemRoot") if k in os.environ}
    env.update(PGHOST="127.0.0.1", PGPORT=str(port), PGDATABASE=database,
               PGUSER=urllib.parse.unquote(url.username),
               PGPASSWORD=urllib.parse.unquote(url.password),
               PGCONNECT_TIMEOUT="5", PGOPTIONS="-c statement_timeout=10000")
    command = ["psql", "-X", "-qAtw", "-v", "ON_ERROR_STOP=1"]
    for name, value in params.items():
        command.extend(["-v", f"{name}={value}"])
    result = subprocess.run(command + ["-f", "-"], input=sql, capture_output=True, text=True,
                            env=env, timeout=20, check=False)
    require(result.returncode == 0, "Fixture SQL failed. Check the disposable Compose seed.")
    return result.stdout.strip()


def queue_proposal(dsn, fixture, create_table=False):
    sql = FIXTURE_GUARD
    if create_table:
        sql += 'CREATE TABLE public.:"fixture" (customer_id integer);\n'
    action = action_type(fixture)
    ids = fixture_sql(dsn, sql + QUEUE_SQL, fixture=fixture, statement=statement(fixture),
                      category=fixture.split("_")[0], kind="table" if action == ACTION else "index",
                      action=action).split("|")
    require(len(ids) == 2
            and all(re.fullmatch(r"[1-9]\d{0,18}", value) and integer(int(value))
                    for value in ids), "Could not seed exactly one fixture proposal")
    return int(ids[0]), int(ids[1])


def seed(dsn):
    fixture = "phase14_" + secrets.token_hex(6)
    return fixture, *queue_proposal(dsn, fixture, create_table=True)


def reviewed_hash(api, fixture, queue, finding):
    sql = statement(fixture)
    action = action_type(fixture)
    pending = api("GET", "/actions/pending?database=testdb")
    rows = pending.get("pending")
    require(type(rows) is list and pending.get("errors") == [] and integer(pending.get("total"))
            and pending["total"] == len(rows) and all(type(item) is dict for item in rows),
            "Missing, incomplete or empty pending queue")
    candidates = [item for item in rows if item.get("id") == queue]
    require(len(candidates) == 1, "Expected one matching proposal in the pending queue")
    row = candidates[0]
    require(row.get("database_name") == "testdb" and row.get("identity_key") == fixture
            and integer(row.get("id")) and integer(row.get("finding_id"))
            and row["finding_id"] == finding and row.get("proposed_sql") == sql
            and row.get("action_risk") == "moderate" and row.get("action_type") == action
            and row.get("status") == "pending", "Pending proposal differs from the fixture")
    detail = api("GET", f"/approvals/{queue}?database=testdb")
    card = detail.get("card")
    require(detail.get("eligible") is True and type(card) is dict
            and card.get("database") == "testdb" and integer(card.get("queue_id"))
            and card["queue_id"] == queue and card.get("sql") == sql
            and card.get("status") == "pending" and card.get("action_type") == action
            and type(card.get("risk")) is dict and card["risk"].get("tier") == "moderate"
            and opaque(card.get("card_hash")) and re.fullmatch("[a-f0-9]{64}", card["card_hash"]),
            "Proposal changed, is ineligible or lacks a valid review hash")
    source = card.get("finding")
    require(type(source) is dict and integer(source.get("id")) and source["id"] == finding
            and source.get("object") == fixture and source.get("category") == fixture.split("_")[0],
            "Approval card no longer describes the seeded finding")
    return card["card_hash"]


def approve(api, fixture, queue, finding):
    seen = reviewed_hash(api, fixture, queue, finding)
    reply = api("POST", f"/approvals/{queue}/approve?database=testdb", {"card_hash": seen})
    log = reply.get("action_log_id")
    require(reply.get("ok") is True and reply.get("executed") is True
            and reply.get("status") == "approved" and reply.get("database") == "testdb"
            and integer(reply.get("queue_id")) and reply["queue_id"] == queue and integer(log),
            "No confirmed fixture execution. Inspect the outcome before retrying.")
    action = api("GET", f"/actions/{log}?database=testdb")
    before = action.get("before_state", {})
    require(type(before) is dict and "covered_by" not in before
            and action.get("record_kind") == "executed" and action.get("id") == str(log)
            and action.get("database_name") == "testdb" and action.get("outcome") == "success"
            and action.get("finding_id") == str(finding)
            and action.get("sql_executed") == statement(fixture),
            "Execution ledger does not confirm the approved fixture change")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    modes = ["login", "single-login", "single-resume", "approve"]
    parser.add_argument("operation", choices=modes)
    parser.add_argument("cookie_jar")
    args = parser.parse_args()
    url = os.environ.get("API_URL", "")
    single = [os.environ.get("SAGE_PG_DATABASE", "")]
    if args.operation in ("login", "single-login"):
        login(url, args.cookie_jar, FLEET if args.operation == "login" else single)
        return
    api = Session(url, args.cookie_jar)
    api.cookies.load(ignore_discard=True)
    if args.operation == "approve":
        account(api)
        inventory(api, FLEET)
        approve(api, *seed(os.environ.get("PG_URL", "")))
    else:
        resume(api, single)


if __name__ == "__main__":
    try:
        main()
    except Invalid as error:
        sys.exit(f"Fixture check failed. {error}")
    except (OSError, ValueError, subprocess.SubprocessError):
        sys.exit("Check fixture URL, session file and psql. Inspect state before retrying.")
