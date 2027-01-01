"""Reclaimable space and dense controls in disposable shops, never a rebuild."""
from __main__ import record
import os
from contextlib import contextmanager
import kit

MARKERS = ("l2_", "bloat", "repack", "unused space", "reclaim")
ROUTES = ("findings", "decisions?verdict=parked", "recommendations",
          "snapshots/latest?metric=tables", "home", "briefings",
          "decisions?database=jr_advice&verdict=parked", "decisions?database=jr_advice")
INTERVAL = 60

# Each independent shop gets a distinct row shape and delete fraction.
# Keep the data below the toast threshold and spread survivors throughout each file.
SERIES = {
    "orders": ("INSERT INTO l2_seed SELECT i, repeat('o', 740) "
               "FROM generate_series(1, 1540000) g(i)", 6, 8),
    "dispatch": ("INSERT INTO l2_seed SELECT i, repeat('d', 950) "
                 "FROM generate_series(1, 1210000) g(i)", 7, 8),
    "exports": ("INSERT INTO l2_seed SELECT i, repeat('e', 1100) "
                "FROM generate_series(1, 1060000) g(i)", 6, 7),
    "batches": ("INSERT INTO l2_seed SELECT i, repeat('b', 1320) "
                "FROM generate_series(1, 894000) g(i)", 6, 8),
    "archive": ("INSERT INTO l2_seed SELECT i, repeat('a', 1560) "
                "FROM generate_series(1, 737000) g(i)", 7, 8),
}
DELETES = {
    6: "DELETE FROM l2_history WHERE id % 10 < 6",
    7: "DELETE FROM l2_history WHERE id % 10 < 7",
}
MORE = {
    7: "DELETE FROM l2_queue WHERE id % 10 < 7",
    8: "DELETE FROM l2_queue WHERE id % 10 < 8",
}

SIZES = """
SELECT relname, pg_relation_size(oid), relpages, round(reltuples::numeric)
FROM pg_class
WHERE relname IN ('l2_history','l2_queue','l2_seed') AND relkind = 'r'
ORDER BY relname
"""


def inspect(inst):
    rows = {}
    for line in inst.sql(SIZES).splitlines():
        name, size, pages, count = line.split("|")
        rows[name] = [int(size), int(pages), int(count)]
    record("truth", shape=os.environ["PROFILE"], relations=rows)
    return rows


@contextmanager
def populated_shop():
    # This time the shop already owns its stock at the first collection.
    inst = kit.Instance("advice", None, True)
    try:
        inst.create()
        stock(inst)
        up, _ = inst.start()
        if not up:
            raise RuntimeError("study instance did not start")
        yield inst
    finally:
        inst.drop()


def setup(inst):
    inspect(inst)


def stock(inst):
    fill, first, second = SERIES[os.environ["PROFILE"]]
    inst.sql("CREATE TABLE l2_seed (id integer NOT NULL, payload text NOT NULL)")
    inst.sql(fill)
    inst.sql("CREATE TABLE l2_history AS SELECT * FROM l2_seed ORDER BY id")
    inst.sql("CREATE TABLE l2_queue AS SELECT * FROM l2_seed ORDER BY id")
    inst.sql("ANALYZE l2_seed")
    inst.sql(DELETES[first])
    inst.sql(MORE[second])
    inst.sql("VACUUM (ANALYZE) l2_history")
    inst.sql("VACUUM (ANALYZE) l2_queue")
    rows = inspect(inst)
    actual = inst.sql("SELECT (SELECT count(*) FROM l2_seed), "
                      "(SELECT count(*) FROM l2_history), (SELECT count(*) FROM l2_queue)")
    baseline, hrows, qrows = (int(n) for n in actual.split("|"))
    record("truth", deleted=[first/10, second/10], actual=[baseline, hrows, qrows])
    for name, count, fraction in (("l2_seed", baseline, 0),
                                  ("l2_history", hrows, first), ("l2_queue", qrows, second)):
        size, pages, estimate = rows[name]
        if size < 2**30 or pages <= 0 or count * 10 != (10 - fraction) * baseline:
            raise ValueError("case did not produce the intended size and density")


def work(inst, stop):
    while not stop.wait(120):
        inspect(inst)
