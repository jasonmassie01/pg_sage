"""Fresh order and return indexes. No production data or repair instructions."""
from __main__ import record
from contextlib import contextmanager
import os

import kit

MARKERS = ("l10_", "duplicate", "review", "digest", "summary", "coverage", "briefing")
ROUTES = ("findings", "home", "snapshots/latest", "cases", "briefings",
          "briefings/latest", "fleet/findings")
INTERVAL = 45
ROWS = {
    "dairy": "INSERT INTO l10_orders SELECT i, i % 503 FROM generate_series(1,44700) g(i)",
    "parcel": "INSERT INTO l10_orders SELECT i, i % 809 FROM generate_series(1,57900) g(i)",
    "florist": "INSERT INTO l10_orders SELECT i, i % 433 FROM generate_series(1,75200) g(i)",
    "grocery": "INSERT INTO l10_orders SELECT i, i % 127 FROM generate_series(1,89300) g(i)",
    "office": "INSERT INTO l10_orders SELECT i, i % 997 FROM generate_series(1,98600) g(i)",
}


@contextmanager
def daily_instance():
    # The only product override is the wait for the next weekly digest.
    # No change to collection, analysis, suppression or delivery policy.
    inst = kit.Instance("morning", None, True)
    try:
        inst.create()
        with (inst.dir/"config.yaml").open("a", encoding="utf8") as config:
            config.write("\nbriefing:\n  schedule: '*/4 * * * *'\n")
        up, _ = inst.start()
        if not up:
            raise RuntimeError("isolated scheduled instance did not start")
        yield inst
    finally:
        inst.drop()


def setup(inst):
    inst.sql("CREATE TABLE l10_orders (id int PRIMARY KEY, shop int NOT NULL)")
    inst.sql(ROWS[os.environ["PROFILE"]])
    inst.sql("CREATE TABLE l10_returns (id int PRIMARY KEY, item int NOT NULL)")
    inst.sql("INSERT INTO l10_returns SELECT id, id%283 FROM l10_orders WHERE id%3=0")
    inst.sql("CREATE INDEX l10_orders_shop ON l10_orders(shop)")
    inst.sql("CREATE INDEX l10_returns_item ON l10_returns(item)")
    inst.sql("ANALYZE l10_orders")
    inst.sql("ANALYZE l10_returns")


def observed(inst):
    return inst.sql("""
        SELECT tablename, indexname FROM pg_indexes
        WHERE schemaname='public' AND tablename IN ('l10_orders', 'l10_returns')
        ORDER BY 1,2
    """).splitlines()


def work(inst, stop):
    initial = observed(inst)
    record("truth", event="quiet", indexes=initial)
    if len(initial) != 4:
        raise ValueError("incorrect quiet fixture")
    if stop.wait(660):
        return
    inst.sql("CREATE INDEX l10_orders_replica ON l10_orders(shop)")
    inst.sql("CREATE INDEX l10_returns_replica ON l10_returns(item)")
    after = observed(inst)
    record("truth", event="duplicates", indexes=after)
    if len(after) != 6:
        raise ValueError("duplicates not present")
    stop.wait()
