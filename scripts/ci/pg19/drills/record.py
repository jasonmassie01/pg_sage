"""Emit only synthetic events from the isolated physical copy lab."""
from hashlib import sha256
import json
from pathlib import Path
import re
import sys

PACKAGE = "github.com/pg-sage/sidecar/internal/drill"
ROOT = "TestPhysicalRestore"
SUMMARY = re.compile(r'^DRILL_(OPEN|STOP|RESULT|PEER|SETUP_FAIL) [0-9a-z_ .-]+$')
TEST = re.compile(r'^Test[A-Za-z0-9_]+(?:/[a-zA-Z0-9_#%.,+=-]+)*$')


def check(condition, reason):
    if not condition:
        raise ValueError(reason)


def main():
    major, binary, path, status = sys.argv[1:]
    raw = Path(path).read_bytes()
    check(0 < len(raw) < 2097152 and raw.endswith(b"\n"), "invalid log")
    events = [json.loads(row) for row in raw.splitlines()]
    print("DRILL_LOG", major, binary, status, len(raw), sha256(raw).hexdigest())
    for event in events:
        check(event.get("Package") == PACKAGE, "package")
        name = event.get("Test")
        if name:
            check(TEST.fullmatch(name), "test")
        action = event["Action"]
        if action in ("run", "pass", "fail", "skip"):
            print("DRILL_TEST", major, name or "drill", action)
        line = event.get("Output", "").strip()
        if SUMMARY.fullmatch(line) or line.startswith("coverage: "):
            print(line)
        elif re.match(r"^[a-z_]+_test\.go:[0-9]+:", line):
            if not re.search(r"postgres:|host=|(?:dsn|password|token)=", line, re.I):
                print("DRILL_CHECK", line[:220])
    check(not any(e["Action"] == "skip" for e in events), "skipped test")
    check(events[-1]["Action"] in ("pass", "fail"), "no package conclusion")
    check((events[-1]["Action"] == "pass") == (status == "0"), "status mismatch")
    check(status == "0", "test failed")
    passed = [e["Test"] for e in events if e["Action"] == "pass" and e.get("Test")]
    check(sum(name.startswith(ROOT) for name in passed) == 10, "physical test count")
    check(sum(name.startswith("TestRecoveryEvidence") for name in passed) >= 9, "time checks")
    check(len(passed) >= 50, "missing focused cases")
    check(sum("DRILL_RESULT " in e.get("Output", "") for e in events) == 9, "drill count")


if __name__ == "__main__":
    main()
