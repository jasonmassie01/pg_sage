"""Functional executor checks on the two disposable Compose members only."""

import argparse
import json
import os
import secrets
import subprocess
import sys
import time

import reviewed_fixture as client
from reviewed_fixture import integer, require
from reviewed_fixture import queue_proposal as queue


def stop_cycle(api, first, second):
    # Confirm both SQL readers before taking a latch we would be unable to verify.
    for database, dsn in zip(client.FLEET, (first, second)):
        ready = client.fixture_sql(dsn, """
            SELECT 1 WHERE current_database() = :'expected'
              AND to_regclass('public.partitioned_orders') IS NOT NULL
              AND EXISTS (SELECT 1 FROM sage.snapshots)
              AND has_table_privilege('sage.action_log', 'SELECT')
        """, database, expected=database)
        require(ready == "1", "Expected both initialized, collecting Compose databases")
    client.resume(api, client.FLEET, lambda: watch(first, second))


def watch(first, second):
    def counters():
        values = []
        for database, dsn in zip(client.FLEET, (first, second)):
            text = client.fixture_sql(dsn, """
                SELECT (SELECT coalesce(max(id), 0) FROM sage.action_log),
                       (SELECT coalesce(max(id), 0) FROM sage.snapshots)
            """, database)
            require(len(text.split("|")) == 2 and all(v.isdecimal() for v in text.split("|")),
                    "Unreadable stopped-state counters. Inspect the fixture.")
            values.append(tuple(map(int, text.split("|"))))
        return values

    before = counters()
    time.sleep(15)  # Three collection intervals in config.test.yaml.
    for (log, snapshot), (next_log, next_snapshot) in zip(before, counters()):
        require(log == next_log and next_snapshot > snapshot,
                "Expected active collection without new actions. Inspect the stopped fixture.")


def prepare(dsn):
    name = "phase3_" + secrets.token_hex(6)
    client.fixture_sql(dsn, client.FIXTURE_GUARD + """
        CREATE TABLE public.:"child" (
          id serial PRIMARY KEY, customer_id integer REFERENCES public.customers(id),
          region text, status text
        );
        CREATE INDEX :"unused" ON public.:"child" (region);
        CREATE INDEX :"first" ON public.:"child" (status);
        CREATE INDEX :"second" ON public.:"child" (status);
        COMMIT;
    """, child=name, unused=name + "_unused", first=name + "_first", second=name + "_second")
    return name


# Match relation and leading column, not a substring of another table's index definition.
# Include only automatic, successful actions with a resolved finding after the starting log ID.
EVIDENCE = """
WITH indexes AS (
    SELECT c.relname, a.attname
    FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid
    JOIN pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = i.indkey[0]
    WHERE i.indrelid = to_regclass('public.' || :'child')
      AND i.indisvalid AND i.indisready AND i.indpred IS NULL
)
SELECT json_build_object(
    'unused', CASE WHEN to_regclass('public.' || :'unused') IS NULL THEN false
                   WHEN EXISTS (SELECT 1 FROM indexes
                                WHERE relname = :'unused' AND attname = 'region') THEN true END,
    'first', CASE WHEN to_regclass('public.' || :'first') IS NULL THEN false
                  WHEN EXISTS (SELECT 1 FROM indexes
                               WHERE relname = :'first' AND attname = 'status') THEN true END,
    'second', CASE WHEN to_regclass('public.' || :'second') IS NULL THEN false
                   WHEN EXISTS (SELECT 1 FROM indexes
                                WHERE relname = :'second' AND attname = 'status') THEN true END,
    'fk', EXISTS (SELECT 1 FROM indexes WHERE attname = 'customer_id'),
    'tip', (SELECT coalesce(max(id), 0) FROM sage.action_log),
    'logs', coalesce((
       SELECT json_agg(l.sql_executed)
         FROM sage.action_log l JOIN sage.findings f ON f.id=l.finding_id
        WHERE l.id > :'tip'::bigint AND l.approved_by IS NULL AND l.outcome = 'success'
          AND :'child' = 'orders' AND f.status='resolved' AND f.action_log_id=l.id
          AND f.object_identifier IN ('public.idx_orders_region', 'public.idx_orders_status',
                                      'public.idx_orders_status_dup', 'public.orders(customer_id)')
          AND f.category IN ('unused_index','duplicate_index','missing_fk_index')
          AND NOT (coalesce(l.before_state::jsonb,'{}'::jsonb) ? 'covered_by')
    ), '[]'::json))
WHERE EXISTS (
    SELECT 1 FROM pg_constraint c JOIN pg_attribute a
      ON a.attrelid=c.conrelid AND a.attnum=c.conkey[1]
     WHERE c.conrelid=to_regclass('public.' || :'child') AND c.contype='f'
       AND c.confrelid='public.customers'::regclass AND a.attname='customer_id'
)
"""


def state(dsn, name, tip):
    if name == "orders":
        indexes = ("idx_orders_region", "idx_orders_status", "idx_orders_status_dup")
    else:
        indexes = (name + "_unused", name + "_first", name + "_second")
    text = client.fixture_sql(dsn, EVIDENCE, child=name, unused=indexes[0], first=indexes[1],
                              second=indexes[2], tip=tip)
    require(text, "Missing the expected foreign key on the fixture")
    row = json.loads(text, object_pairs_hook=client.object_fields)
    require(type(row) is dict and integer(row.get("tip"), 0) and type(row.get("logs")) is list
            and all(type(row.get(field)) is bool for field in ("unused", "first", "second", "fk")),
            "Incomplete fixture index evidence")
    return row


def reviewed(api, dsn, name, tip):
    for i, identity in enumerate((name + "_unused", name + "_second", name)):
        client.approve(api, identity, *queue(dsn, identity))
        proof = state(dsn, name, tip)
        require(proof["unused"] is False and proof["first"] is True
                and proof["second"] is (i == 0) and proof["fk"] is (i == 2),
                "Catalog does not match the approved fixture action. Inspect before retrying.")


def automatic(dsn, tip, attempts):
    # A mutable fixture must already be provisioned for automatic work with aged evidence.
    # Never raise trust, backdate evidence, or approve an item to satisfy this check.
    for _ in range(attempts):
        time.sleep(5)
        proof = state(dsn, "orders", tip)
        if proof["unused"] or proof["first"] == proof["second"] or not proof["fk"]:
            continue
        dropped = "idx_orders_status_dup" if proof["first"] else "idx_orders_status"
        required = [
            'DROP INDEX CONCURRENTLY "public"."idx_orders_region";',
            f'DROP INDEX CONCURRENTLY "public"."{dropped}";',
            'CREATE INDEX CONCURRENTLY ON "public"."orders" ("customer_id");',
        ]
        if proof["tip"] > tip and all(sql in proof["logs"] for sql in required):
            return
    raise client.Invalid("Missing automatic index effects and matching fresh action records")


def mode(api, target):
    config = api("GET", "/config/global")
    generation = config.get("active_generation")
    require(config.get("mode") == "fleet" and integer(generation)
            and type(config.get("read_only", False)) is bool
            and integer(config.get("desired_generation"))
            and config["desired_generation"] == generation,
            "Expected a stable active fixture configuration")
    if config.get("read_only") is True:
        try:
            api("PUT", "/config", {"expected_generation": generation})
        except client.Refused as error:
            if error.status == 503:
                return "reviewed", generation
            raise
        raise client.Invalid("Read-only fixture accepted a config write")
    database = target["database_id"]
    require(integer(database), "Missing managed fixture database ID")
    policy = api("GET", f"/config/databases/{database}")
    values = policy.get("config")
    require(integer(policy.get("database_id")) and policy["database_id"] == database
            and type(values) is dict and integer(policy.get("desired_generation"))
            and integer(policy.get("active_generation"))
            and policy["active_generation"] == policy["desired_generation"]
            and type(values.get("trust.level")) is dict
            and type(values.get("execution_mode")) is dict
            and values["trust.level"].get("value") == "autonomous"
            and values["execution_mode"].get("value") == "auto",
            "Mutable fixtures require a pre-provisioned autonomous testdb with aged evidence")
    return "automatic", (generation, policy["active_generation"])


def check(api, dsn, attempts=12):
    user = client.account(api)
    original = client.inventory(api, client.FLEET)
    target = original["targets"][0]
    branch, version = mode(api, target)
    name = prepare(dsn) if branch == "reviewed" else "orders"
    before = state(dsn, name, 0)
    require(before["unused"] and before["first"] and before["second"] and not before["fk"],
            "Expected both duplicate indexes, region index and uncovered FK before execution")
    if branch == "reviewed":
        reviewed(api, dsn, name, before["tip"])
        current = api("GET", "/config/global")
        require(current.get("read_only") is True and current.get("active_generation") == version
                and current.get("desired_generation") == version, "Unexpected configuration change")
    else:
        automatic(dsn, before["tip"], attempts)
        require(mode(api, target) == (branch, version), "Automatic fixture policy changed")
    require(client.account(api) == user and client.inventory(api, client.FLEET) == original,
            "Fixture account or registrations changed")
    return branch


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("operation", choices=["fleet-resume", "executor"])
    parser.add_argument("cookie_jar")
    args = parser.parse_args()
    api = client.Session(os.environ.get("API_URL", ""), args.cookie_jar)
    api.cookies.load(ignore_discard=True)
    dsn = os.environ.get("PG_URL", "")
    if args.operation == "fleet-resume":
        other = os.environ.get("PG_URL_2", "")
        stop_cycle(api, dsn, other)
    else:
        print(check(api, dsn))


if __name__ == "__main__":
    try:
        main()
    except client.Invalid as error:
        sys.exit(f"Fixture check failed. {error}")
    except (OSError, ValueError, subprocess.SubprocessError):
        sys.exit("Check the local fixture, current inventory, stop state and psql connection.")
