"""Read only what the dashboard user sees, while a fixture supplies the workload."""
from datetime import datetime, timezone
from pathlib import Path
from threading import Event, Thread
from time import monotonic
import json
import os
import re
import subprocess

from playwright.sync_api import Error as BrowserError
import kit
import visible
import receiver
from collections import Counter

ARM = os.environ["STUDY_ARM"]
ROOT = Path(os.environ["STUDY_DIR"])
SECONDS = int(os.environ["STUDY_SECONDS"])
START = monotonic()
ERRORS = (kit.Stuck, BrowserError, OSError, ValueError, RuntimeError, subprocess.SubprocessError)


def record(filename, **values):
    row = dict(elapsed=round(monotonic() - START, 3),
               utc=datetime.now(timezone.utc).isoformat(), **values)
    with (ROOT / (filename + ".jsonl")).open("a", encoding="utf8") as f:
        f.write(json.dumps(row, separators=(",", ":")) + "\n")


def endpoint(person, route):
    try:
        status, body = person.api("GET", "/api/v1/" + route, timeout=8000)
        data = visible.sample(status, body)
        keys = [] if not isinstance(body, dict) else sorted(
            k for k in body if re.fullmatch("[a-z_]{1,35}", k) and not visible.REJECT.search(k))
        return dict(status=status, fields=keys, data=data)
    except ERRORS as err:
        return dict(status=0, error=type(err).__name__)


def home(person, markers):
    try:
        person.open("/#/settings?section=backups")
        history = person.page.get_by_text("Restore history and backup isolation", exact=True)
        expanded = history.count() == 1 and history.is_visible()
        if expanded and not history.locator("..").evaluate("node => node.open"):
            history.click(timeout=5000)
        text = person.loaded_text(person.page)
        lines = [s[:400] for s in text.splitlines()
                 if visible.related(s, markers + ("jr_advice", "unknown", "passed", "failed"))
                 and not visible.REJECT.search(s)]
        return dict(readable=bool(text), expanded=expanded, lines=lines[:50])
    except ERRORS as err:
        return dict(readable=False, error=type(err).__name__)


def collect(person, index, module):
    payload = {}
    routes = module.ROUTES
    if index % 12 == 0:
        routes += getattr(module, "SLOW_ROUTES", ())
    for route in routes:
        payload[route] = endpoint(person, route)
    if index % 5 == 0:
        payload["display"] = home(person, module.MARKERS)
    record("readings", index=index, payload=payload)
    codes = {key: result.get("status") for key, result in payload.items() if key != "display"}
    if index % 5 == 0:
        print("STUDY", ARM, index, int(monotonic()-START), codes, flush=True)
    return codes.get("findings") == 200


def busy(inst, stop):
    # Ordinary analytical load, interspersed with a bigger batch once a minute.
    index = 0
    while not stop.is_set():
        start = monotonic()
        batch = index % 30 == 0
        query = ("SELECT sum(i::bigint) FROM generate_series(1,200000) g(i)" if batch else
                 "SELECT sum(i::bigint) FROM generate_series(1,5000) g(i)")
        result = inst.sql(query)
        record("load", batch=batch, ok=result == ("20000100000" if batch else "12502500"),
               elapsed_ms=round((monotonic()-start)*1000, 2))
        index += 1
        stop.wait(max(0, 2-(monotonic()-start)))


def observe(inst, person, module):
    stop = Event()
    def guarded(f):
        try:
            f(inst, stop)
        except ERRORS as err:
            record("progress", phase="workload_failure", reason=type(err).__name__)

    background = [Thread(target=guarded, args=(f,), daemon=True)
                  for f in (module.work, busy)]
    for th in background:
        th.start()
    ok = 0
    try:
        index = 0
        while monotonic()-START < SECONDS:
            if any(not th.is_alive() for th in background):
                raise RuntimeError("workload ended early")
            ok += collect(person, index, module)
            if not ok and index == 1:
                raise RuntimeError("missing user findings")
            index += 1
            wait = min(SECONDS, index*module.INTERVAL) - (monotonic()-START)
            stop.wait(max(0, wait))
        ok += collect(person, index, module)
        record("progress", phase="end", samples=index+1, successful=ok)
        if ok != index+1:
            raise RuntimeError("incomplete observation")
    finally:
        stop.set()
        for th in background:
            th.join(12)


def main():
    global START
    if not os.environ.get("GITHUB_ACTIONS") or os.environ.get("JOURNEY_ENV"):
        raise RuntimeError("hosted defaults required")
    kit.require_sandbox()
    import __main__, sys
    sys.modules["observe"] = __main__
    import workload as module
    record("progress", phase="sandbox")
    with kit.install("advice") as inst:
        record("progress", phase="binary")
        with kit.browser(inst) as person:
            record("progress", phase="display")
            module.setup(inst)
            START = monotonic()
            record("progress", phase="started", arm=ARM, seconds=SECONDS)
            observe(inst, person, module)
            # The unmodified fixture is the private stdout receiver. Count only
            # emitted digest headings. Do not export diagnostic or startup logs.
            with inst.log.open("rb") as output:
                kinds = Counter(k for line in output if (k := receiver.family(line)))
            record("progress", phase="stdout", receipts=kinds)


if __name__ == "__main__":
    try:
        main()
    except ERRORS as err:
        record("progress", phase="failed", reason=type(err).__name__)
        print("STUDY stopped", type(err).__name__, flush=True)
        raise SystemExit(1) from None
