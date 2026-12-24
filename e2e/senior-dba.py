"""Run the Senior DBA Playwright journey on a fresh local Windows Docker Desktop fixture."""

import argparse
import http.client
import json
import os
from pathlib import Path
import re
import secrets
import subprocess as sp
import sys
import time

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent / "scripts" / "senior-dba-demo"))
import launch as demo

# verify_review also checks the trigger, proposal binding and unread state before Chromium.
NO_EXECUTION = """
SELECT current_database()='orders'
 AND (SELECT count(*) FROM sage.plan_step)=1
 AND EXISTS (SELECT FROM sage.plan_step WHERE plan_id=1 AND ordinal=1 AND state='pending'
   AND attempt=0 AND claimed_by IS NULL AND claimed_until IS NULL AND executed_at IS NULL
   AND queue_id IS NULL AND action_log_id IS NULL AND decision_id IS NULL AND verdict IS NULL)
 AND NOT EXISTS (SELECT FROM sage.plan_event WHERE kind IN
   ('step_started','step_executed','step_reverted','verdict','completed'))
 AND NOT EXISTS (SELECT FROM sage.plan_step_approval)
 AND NOT EXISTS (SELECT FROM sage.execution_attempt)
 AND NOT EXISTS (SELECT FROM sage.action_queue)
 AND NOT EXISTS (SELECT FROM sage.action_log)
 AND to_regclass('public.pilot_ops_region') IS NULL
 AND NOT EXISTS (SELECT FROM pg_index WHERE indrelid='public.pilot_ops'::regclass)
"""

UNAPPROVED = """
SELECT NOT EXISTS (SELECT FROM sage.plan_approval)
 AND NOT EXISTS (SELECT FROM sage.plan_event WHERE kind IN ('approved','voided'))
"""

# All journeys open the latest grade only as the original reviewer.
RECEIPT = """
SELECT (SELECT count(*) FROM sage.plan)=1
 AND (SELECT count(*) FROM sage.review_view)=1
 AND EXISTS (SELECT FROM sage.review_view v JOIN sage.users u ON u.id=v.user_id
   JOIN sage.review_proposal b ON b.run_id=v.run_id
   JOIN sage.plan p ON p.id=b.plan_id AND p.plan_hash=b.plan_hash
   JOIN sage.review_plan rp ON rp.run_id=b.run_id AND rp.plan_id=p.id AND rp.plan_hash=p.plan_hash
   WHERE u.email='reviewer@example.invalid' AND u.role='admin' AND v.viewed_at IS NOT NULL
   AND p.id=1 AND b.database_name='orders' AND b.physical_database=current_database()
   AND v.run_id=(SELECT max(id) FROM sage.review_run
     WHERE database_name='orders' AND status IN ('done','partial')))
"""

REJECTED = """
SELECT (SELECT count(*) FROM sage.plan_event WHERE kind='rejected')=1
 AND EXISTS (SELECT FROM sage.plan p JOIN sage.plan_event e
   ON e.plan_id=p.id AND e.plan_hash=p.plan_hash
   JOIN sage.review_view v ON e.actor='user:'||v.user_id::text
   WHERE p.id=1 AND p.status='rejected' AND e.kind='rejected'
   AND e.detail->>'from_status'='proposed'
   AND e.detail->>'reason'='Wait for the batch job before adding another index')
"""

APPROVED = """
SELECT (SELECT count(*) FROM sage.plan_approval)=1
 AND (SELECT count(*) FROM sage.plan_event WHERE kind='approved')=1
 AND NOT EXISTS (SELECT FROM sage.plan_event WHERE kind IN ('rejected','voided'))
 AND EXISTS (SELECT FROM sage.plan p JOIN sage.plan_approval a
   ON a.plan_id=p.id AND a.plan_hash=p.plan_hash
   JOIN sage.review_view v ON v.user_id=a.approver_user_id
   JOIN sage.users u ON u.id=v.user_id
   JOIN sage.review_proposal b ON b.plan_id=p.id AND b.run_id=v.run_id
   JOIN sage.plan_event e ON e.plan_id=p.id AND e.plan_hash=p.plan_hash AND e.kind='approved'
   WHERE p.id=1 AND p.status='approved' AND a.voided_at IS NULL
   AND a.mode='all' AND a.via='ui' AND a.up_to_ordinal IS NULL
   AND b.expires_at>clock_timestamp() AND a.decided_at<b.expires_at
   AND e.step_id IS NULL AND e.actor='user:'||u.id::text
   AND e.detail->>'approval_id'=a.id::text AND e.detail->>'mode'='all'
   AND e.detail->>'via'='ui' AND e.detail#>>'{review_authority,kind}'='user'
   AND e.detail#>>'{review_authority,owner}'=u.id::text
   AND (e.detail#>>'{review_authority,created_us}')::bigint
       =(extract(epoch FROM u.created_at)*1000000)::bigint)
"""

FIRST_VISIT = """
SELECT (SELECT count(*) FROM sage.plan WHERE status='proposed' AND id=1)=1
 AND NOT EXISTS(SELECT FROM sage.plan_event WHERE kind='rejected')
"""


def browser(port, password, evidence, case, deadline):
    allowed = {"PATH", "SYSTEMROOT", "HOME", "TEMP", "TMP", "USERPROFILE",
               "APPDATA", "LOCALAPPDATA", "COMSPEC"}
    env = {k: v for k, v in os.environ.items() if k.upper() in allowed}
    data = {"email": demo.EMAIL, "password": password, "port": port, "case": case}
    if evidence:
        data["dir"] = str(evidence.resolve())
    timeout = min(260, deadline - time.monotonic()) if deadline else 260
    demo.require(timeout > 0, "The approval window closed before the browser started.")
    result = sp.run(["node", str(HERE / "senior-dba.cjs")], env=env, cwd=HERE,
                    input=json.dumps(data).encode(), capture_output=True, timeout=timeout)
    # Never forward browser diagnostics, which may contain inputs or session data.
    passed = []
    for line in result.stdout.decode("utf8", errors="replace").splitlines():
        if line.startswith(("CHECK-", "layout ", "API requests ", "Fixture stopped ")):
            print(line.replace(password, "<private>"), flush=True)
        match = re.match(r"CHECK-(\d+) \[PASS\] ", line)
        if match:
            passed.append(int(match[1]))
    return (result.returncode == 0 and b"[FAIL]" not in result.stdout
            and passed == list(range(1, 21 if case == "journey" else 5)))


def check_decision(query, case, deadline):
    demo.require(query(RECEIPT) == "t", "Expected one reviewer receipt for the latest plan.")
    if case == "approval":
        demo.require(query(APPROVED) == "t", "Missing, stale or incorrectly bound UI approval.")
        demo.require(time.monotonic() < deadline, "Approval exceeded the pre-tick window.")
        print("CHECK-22 [PASS] One live UI approval and one receipt before the first plan tick")
    elif case in ("first", "role"):
        if case == "role":
            demo.require(query("""SELECT count(*)=2
              AND count(*) FILTER (WHERE role='viewer')=1
              AND count(*) FILTER (WHERE role='admin')=1 FROM sage.users""") == "t",
                         "Expected one remaining admin and one viewer.")
        demo.require(query(FIRST_VISIT) == "t", "Expected an unread-to-read transition.")
        print("CHECK-22 [PASS] One reviewer receipt and the plan is still pending")
    else:
        if case == "stale":
            demo.require(query("SELECT count(*)=2 FROM sage.users WHERE role='admin'") == "t",
                         "Expected two distinct administrators.")
        demo.require(query(REJECTED) == "t", "Incorrect rejection or read receipt.")
        print("CHECK-22 [PASS] Exact operator rejection and one receipt for latest grade")


# The query shape belongs to Engine.activePlans. pg_stat_statements proves the
# scheduler read the approved plan, independently of how long the test slept.
ENGINE_READS = """
SELECT COALESCE(sum(calls),0)::bigint FROM pg_stat_statements
 WHERE dbid=(SELECT oid FROM pg_database WHERE datname=current_database())
 AND query LIKE '%SELECT% id FROM sage.plan%WHERE status IN%ORDER BY (id <=%id LIMIT%'
 AND query NOT LIKE '%pg_stat_statements%'
"""

NO_DDL = """
SELECT NOT EXISTS (SELECT FROM sage.execution_attempt)
 AND NOT EXISTS (SELECT FROM sage.plan_step WHERE executed_at IS NOT NULL)
 AND NOT EXISTS (SELECT FROM sage.plan_event WHERE kind IN
   ('step_executed','step_reverted','completed'))
 AND NOT EXISTS (SELECT FROM pg_index WHERE indrelid='public.pilot_ops'::regclass)
 AND to_regclass('public.pilot_ops_region') IS NULL
 AND EXISTS (SELECT FROM sage.plan_approval WHERE plan_id=1)
"""

SUMMARY = """
SELECT p.status, s.state, (SELECT count(*) FROM sage.action_queue),
 (SELECT count(*) FROM sage.action_log), (SELECT count(*) FROM sage.execution_attempt)
 FROM sage.plan p JOIN sage.plan_step s ON s.plan_id=p.id
 WHERE p.id=1 AND s.ordinal=1
"""


def watch_approval(query, deadline):
    initial = int(query(ENGINE_READS))
    print("Awaiting the scheduled plan check in observation mode.", flush=True)
    while int(query(ENGINE_READS)) <= initial:
        demo.require(time.monotonic() < deadline + 440, "No scheduled engine read observed.")
        demo.require(query(NO_DDL) == "t", "Unexpected execution before the plan check.")
        time.sleep(10)
    # Let the asynchronous processing of the selected row finish.
    time.sleep(25)
    summary = query(SUMMARY)
    demo.require(re.fullmatch(r"[a-z_]+\|[a-z_]+\|\d+\|\d+\|\d+", summary),
                 "Missing or malformed plan summary.")
    print("Plan, stage, queue rows, log rows, attempts", summary)
    demo.require(query(NO_DDL) == "t", "Unexpected change during the scheduled plan check.")
    print("CHECK-24 [PASS] Observed a plan-engine read without execution or index creation")


def run(evidence, case):
    watch = case == "observe"
    if watch:
        case = "approval"
    demo.local_images()
    tag = secrets.token_hex(10)
    demo.require(not demo.resources("container", tag) and not demo.resources("network", tag),
                 "Fixture ID already exists.")
    print("Emergency cleanup command is python scripts/senior-dba-demo/launch.py --down",
          tag, flush=True)
    attached = []
    try:
        db_password, password = secrets.token_hex(24), secrets.token_hex(20)
        pg, query, port = demo.start_db(tag, db_password, attached)
        # The first orchestrator tick is at 900 analyzer seconds plus five.
        # Wait out a UTC rollover before starting that clock for the approval journey.
        if case == "approval":
            demo.wait_for_window(query)
        deadline = time.monotonic() + 600 if case == "approval" else None
        demo.start_web(tag, pg, port, db_password, password, attached)
        demo.wait_for_window(query)
        query((demo.HERE / "seed.sql").read_text(encoding="utf8"))
        demo.verify_review(port, demo.EMAIL, password, query)
        demo.require(query(NO_EXECUTION) == "t" and query(UNAPPROVED) == "t"
                     and demo.published_port(pg) == port
                     and query("SELECT NOT EXISTS(SELECT FROM sage.plan_event "
                               "WHERE kind='rejected')") == "t",
                     "Unexpected activity or changed loopback mapping before the journey.")
        print("CHECK-00 [PASS] One unread pending plan and no action", flush=True)
        try:
            passed = browser(port, password, evidence, case, deadline)
        finally:
            demo.require(query(NO_EXECUTION) == "t", "Unexpected step start, action or index.")
            if case != "approval":
                demo.require(query(UNAPPROVED) == "t", "Unexpected plan approval.")
            print("CHECK-21 [PASS] No stage starts, attempts, queued or logged actions or index")
        check_decision(query, case, deadline)
        demo.require(passed, "The browser did not complete all required checks.")
        if watch:
            watch_approval(query, deadline)
    finally:
        demo.shutdown(tag, attached)
        demo.require(not demo.resources("container", tag) and not demo.resources("network", tag),
                     "Temporary fixture still present. Use the printed cleanup command.")
        print("CHECK-23 [PASS] Removed both containers and the private network", flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__, allow_abbrev=False)
    parser.add_argument("--image", required=True,
                        help="Local pg-sage-local:2.7.0-preview or -rc image")
    parser.add_argument("--evidence", type=Path, help="New or empty screenshot directory")
    modes = parser.add_mutually_exclusive_group()
    parser.set_defaults(case="journey")
    modes.add_argument("--first-visit", action="store_const", const="first", dest="case",
                       help="Use the default API limit and leave the plan pending.")
    modes.add_argument("--approval", action="store_const", const="approval", dest="case",
                       help="Record one UI approval and check for no execution before teardown.")
    modes.add_argument("--stale", action="store_const", const="stale", dest="case",
                       help="Try to approve a plan another admin has just rejected.")
    modes.add_argument("--observe-tick", action="store_const", const="observe", dest="case",
                       help="Approve, then wait for the real plan check (about 16 minutes).")
    modes.add_argument("--role-change", action="store_const", const="role", dest="case",
                       help="Check a role change while a second person has the plan open.")
    args = parser.parse_args()
    if not re.fullmatch(r"pg-sage-local:2\.7\.0-(preview|rc)[.-][a-z0-9][a-z0-9.-]*", args.image):
        parser.error("Expected a local 2.7.0 preview or release candidate tag such as "
                     "pg-sage-local:2.7.0-rc.8.00ff06648")
    if args.evidence:
        args.evidence.mkdir(parents=True, exist_ok=True)
        demo.require(not any(args.evidence.iterdir()), "Choose an empty evidence directory.")
    demo.APP = args.image
    run(args.evidence, args.case)


if __name__ == "__main__":
    try:
        main()
    except demo.DemoError as error:
        sys.exit(str(error))
    except KeyboardInterrupt:
        sys.exit("Journey interrupted.")
    except (OSError, sp.SubprocessError, ValueError, KeyError, http.client.HTTPException) as error:
        sys.exit("Fixture failed (" + type(error).__name__ + "). Check Docker and Playwright.")
