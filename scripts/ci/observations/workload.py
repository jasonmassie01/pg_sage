"""Synthetic default instance. No backup or restore has been run."""
from observe import record

INTERVAL = 30
ROUTES = ("findings", "fleet/recoverability", "databases")
MARKERS = ("backup", "recover", "restor", "drill")


def setup(inst):
    global ROUTES
    if inst.db != "jr_advice":
        raise RuntimeError("unexpected fixture")
    ROUTES += ("databases/jr_advice/restore-drills?limit=20", "databases/jr_advice/backup")


def work(inst, stop):
    record("truth", subject=inst.db, restore_attempts=0)
    stop.wait()
