"""Two observed shape-preserving slowdowns per fresh shop and a steady read."""
from __main__ import record
from time import monotonic
from concurrent.futures import ThreadPoolExecutor
import json
import os

import kit
from sales_queries import SETUP, NARROW, WIDE

MARKERS = ("l3_", "slow query", "regression", "slower", "spill", "query plan")
ROUTES = ("findings", "queries/top", "queries/coverage", "snapshots/latest",
          "home", "cases", "fleet/findings")
INTERVAL = 30
PANEL = {"north": "1", "south": "2", "central": "3", "lakes": "4", "ridge": "5"}
NUMBER = PANEL[os.environ["PROFILE"]]
READS = ("A"+NUMBER, "B"+NUMBER, "C1")
BROAD_START = 665
RECOVER = 1350

# Independent evidence only for the synthetic SELECTs; never read product storage.
METRICS = """
SELECT CASE WHEN query LIKE '%matched_rows%' THEN 'A'
            WHEN query LIKE '%ranked_rows%' THEN 'B' ELSE 'C' END,
       queryid, calls, round(total_exec_time::numeric, 2), temp_blks_written
FROM pg_stat_statements
WHERE dbid = (SELECT oid FROM pg_database WHERE datname = current_database())
  AND (query LIKE 'SELECT l.%AS matched_rows,%FROM l3_sale_line%'
    OR query LIKE 'SELECT %AS ranked_rows,%FROM l3_dispatch%'
    OR query LIKE 'SELECT count(*) AS steady_rows,%FROM l3_sale_line%')
ORDER BY 1,2
"""


def stats(inst):
    code, result, _ = kit.psql(inst.db, METRICS, "study_counts", check=False)
    rows = []
    if not code and result:
        for line in result.splitlines():
            shape, ident, calls, total, temp = line.split("|")
            rows.append([shape, int(ident), int(calls), float(total), int(temp)])
    record("truth", phase="statement_totals", code=code, rows=rows)


def explain(inst, phase, queries):
    for name in READS:
        # Both arms are fixed SELECT constants from the same fixture.
        statement = "EXPLAIN (ANALYZE, FORMAT JSON, BUFFERS) " + queries[name]
        plan = json.loads(kit.psql(inst.db, statement, "study_plan"))[0]
        stack, nodes = [plan["Plan"]], []
        while stack:
            node = stack.pop()
            nodes.append({k: v for k, v in node.items() if k in (
                "Node Type", "Index Name", "Relation Name", "Actual Rows", "Actual Loops",
                "Heap Fetches", "Workers Launched", "Workers Planned", "Plan Rows",
                "Sort Space Type", "Sort Method", "Sort Space Used", "Temp Written Blocks")})
            stack.extend(node.get("Plans", []))
        record("truth", phase=phase, name=name, milliseconds=plan["Execution Time"],
               nodes=nodes, ident=plan.get("Query Identifier"))


def sample(inst, name, broad):
    statement = (WIDE if broad else NARROW)[name]
    started = monotonic()
    out = kit.psql(inst.db, statement, "study_report")
    ms = (monotonic()-started)*1000
    column = {"A": 2, "B": 1, "C": 0}[name[0]]
    count = sum(int(line.split("|")[column]) for line in out.splitlines())
    want = {"A": 6*(465000+23000*int(NUMBER)) if broad else 5460,
            "B": 1500000+73000*int(NUMBER) if broad else 2110, "C": 256}[name[0]]
    record("truth", name=name, broad=broad, client_ms=round(ms, 3), rows=count, expected=want)
    if count != want:
        raise ValueError("unexpected number of rows behind the report")


def setup(inst):
    inst.sql(SETUP)
    explain(inst, "narrow_plan", NARROW)


def work(inst, stop):
    start = monotonic()
    previous = False
    n = 0
    with ThreadPoolExecutor(max_workers=3) as pool:
        while not stop.is_set():
            elapsed = monotonic() - start
            broad = BROAD_START <= elapsed < RECOVER
            if broad != previous:
                record("truth", phase="range_expanded" if broad else "range_restored")
                stats(inst)
                explain(inst, "wide_plan" if broad else "recovered_plan",
                        WIDE if broad else NARROW)
                previous = broad
            tick = monotonic()
            calls = [pool.submit(sample, inst, k, broad) for k in READS]
            for call in calls:
                call.result()
            if n % 5 == 0:
                stats(inst)
            n += 1
            stop.wait(max(0, 7 - (monotonic() - tick)))
    stats(inst)
