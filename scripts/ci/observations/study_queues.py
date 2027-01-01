"""Two self-expiring row lock queues after one full quiet cycle."""
from __main__ import record
from time import monotonic, sleep
import os

import kit

MARKERS = ("l5_", "lock", "stuck", "incident", "holding up", "blocked", "waiting")
ROUTES = ("findings", "incidents/active", "home")
INTERVAL = 5
SLOW_ROUTES = ("snapshots/latest", "incidents", "briefings", "fleet/findings", "cases")

WAITS = """
SELECT count(*),coalesce(round(max(extract(epoch FROM now()-query_start))::numeric,2),0)
FROM pg_stat_activity WHERE datname=current_database()
  AND application_name='l5_queue' AND wait_event_type='Lock'
"""
HELD = """
SELECT count(*) FROM pg_stat_activity WHERE datname=current_database()
  AND application_name='l5_report' AND state='active'
  AND wait_event='PgSleep'
"""
SHAPES = {
    "cart": (3, 1), "invoice": (4, 4), "shipping": (5, 7),
    "inventory": (6, 10), "billing": (7, 13)
}
# Rollback returns the row lock without persisting any application change.
EPISODES = (
    ("orders", "BEGIN; SELECT id FROM orders WHERE id=1 FOR UPDATE; "
     "SELECT pg_sleep(87); ROLLBACK;", "SELECT id FROM orders WHERE id=1 FOR UPDATE;"),
    ("order_items", "BEGIN; SELECT id FROM order_items WHERE id=1 FOR UPDATE; "
     "SELECT pg_sleep(94); ROLLBACK;", "SELECT id FROM order_items WHERE id=1 FOR UPDATE;"),
)


def setup(inst):
    existing = inst.sql("SELECT (SELECT count(*) FROM orders WHERE id=1), "
                        "(SELECT count(*) FROM order_items WHERE id=1)")
    if existing != "1|1":
        raise RuntimeError("missing shop rows")
    record("truth", event="shop_rows", orders=1, order_items=1)


def observe_queue(inst, config, size):
    table, held, waiter = config
    holder = kit.session(inst.db, "l5_report", held)
    # The fixture client accepts further commands until the input pipe closes.
    holder.stdin.close()
    ready, _ = kit.wait_for(lambda: inst.sql(HELD) == "1", 8, 0.25)
    if not ready:
        record("truth", table=table, error="holder_not_observed")
        raise RuntimeError("holder did not reach its wait")
    start = monotonic()
    children = [kit.session(inst.db, "l5_queue", waiter) for _ in range(size)]
    for child in children:
        child.stdin.close()
    record("truth", table=table, event="started", requested=size)
    peak = 0
    while holder.poll() is None and monotonic()-start < 101:
        count, age = inst.sql(WAITS).split("|")
        peak = max(peak, int(count))
        record("truth", table=table, waiting=int(count), oldest=float(age))
        if int(count)==0 and peak:
            break
        sleep(2)
    exits = [p.wait(timeout=12) for p in [holder, *children]]
    record("truth", table=table, event="finished", peak=peak, exits=exits)
    if peak < 3 or any(exits):
        raise RuntimeError("unconfirmed queue")


def work(inst, stop):
    size, phase = SHAPES[os.environ["PROFILE"]]
    record("truth", event="quiet_control", profile=os.environ["PROFILE"])
    if stop.wait(653+phase):
        return
    observe_queue(inst, EPISODES[0], size)
    if stop.wait(113+phase):
        return
    observe_queue(inst, EPISODES[1], 10-size)
    record("truth", event="recovery")
    stop.wait()
