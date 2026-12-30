"""Emit only synthetic events from the isolated physical copy lab."""
from hashlib import sha256
import json
from pathlib import Path
import re
import sys

PREFIX = "github.com/pg-sage/sidecar/"
PACKAGES = {"cmd": "cmd/pg_sage_sidecar", "api": "internal/api", "drill": "internal/drill"}
ROOT = "TestPhysicalRestore"
SUMMARY = re.compile(r'^DRILL_(OPEN|STOP|RESULT|PEER|SETUP_FAIL|CLOCK|PREDICT) [0-9a-z_ .-]+$')
TEST = re.compile(r'^Test[A-Za-z0-9_]+(?:/[a-zA-Z0-9_#%.,+=-]+)*$')


def check(condition, reason):
    if not condition:
        raise ValueError(reason)


def main():
    major, binary, path, status, package = sys.argv[1:]
    check(package in PACKAGES, "unexpected package")
    print("DRILL_PACKAGE", major, package)
    raw = Path(path).read_bytes()
    check(0 < len(raw) < 2097152 and raw.endswith(b"\n"), "invalid log")
    events = [json.loads(row) for row in raw.splitlines()]
    print("DRILL_LOG", major, binary, status, len(raw), sha256(raw).hexdigest())
    for event in events:
        check(event.get("Package") == PREFIX + PACKAGES[package], "package")
        name = event.get("Test")
        if name:
            check(TEST.fullmatch(name), "test")
        action = event["Action"]
        if action in ("run", "pass", "fail", "skip"):
            print("DRILL_TEST", major, name or package, action)
        line = event.get("Output", "").strip()
        if SUMMARY.fullmatch(line) or line.startswith("coverage: "):
            print(line)
        elif re.search(r"[a-z_]+_test\.go:[0-9]+[: ]", line):
            if not re.search(r"postgres:|host=|(?:dsn|password|token)=", line, re.I):
                print("DRILL_CHECK", line[:220])
    check(not any(e["Action"] == "skip" for e in events), "skipped test")
    check(events[-1]["Action"] in ("pass", "fail"), "no package conclusion")
    check((events[-1]["Action"] == "pass") == (status == "0"), "status mismatch")
    check(status == "0", "test failed")
    passed = [e["Test"] for e in events if e["Action"] == "pass" and e.get("Test")]
    if package == "cmd":
        check("TestRestoreEvidenceRegistrationSchedule" in passed, "scheduler cases")
        check(len(passed) >= 3, "missing command tests")
        return
    if package == "api":
        check("TestRestoreEvidenceRegistrationDB_ReusedName" in passed, "registration cases")
        check("TestRestoreEvidenceMuted" in passed, "mute cases")
        check(sum(name.startswith("TestRestoreEvidence") for name in passed) >= 3, "api cases")
        check(len(passed) >= 6, "missing route cases")
        return
    check(sum(name.startswith(ROOT) for name in passed) == 10, "physical test count")
    check(sum(name.startswith("TestRecoveryEvidence") for name in passed) >= 9, "time checks")
    check(len(passed) >= 50, "missing focused cases")
    for kind in ("CLOCK", "PREDICT"):
        key = "DRILL_" + kind + " "
        rows = [e.get("Output", "").strip() for e in events if key in e.get("Output", "")]
        check([int(r.split()[1]) for r in rows] == list(range(1, 14)), "missing clock trial")
        check(all(SUMMARY.fullmatch(r) for r in rows), "invalid clock trial")
    check(sum("DRILL_RESULT " in e.get("Output", "") for e in events) == 9, "drill count")


if __name__ == "__main__":
    main()
