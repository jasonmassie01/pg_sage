"""Read the recorded trial checklist. Do not execute advice or connect to a server."""

from collections import Counter
import json
import sys


PREFIX = "PLANLOG PLAN DATA "
SEQUENCE = ("physical", "default", "logical", "blue", "managed", "unknown", "prior", "future")
FLAGS = " --host=HOST --port=PORT"
STAGES = "vacuumdb --all --analyze-in-stages --missing-stats-only" + FLAGS
FINAL = "vacuumdb --all --analyze-only" + FLAGS


def ordered(words, *tokens):
    cursor = 0
    for token in tokens:
        index = words.find(token, cursor)
        if index < 0:
            return False
        cursor = index + len(token)
    return True


def commands(name, detail):
    if name not in ("physical", "default"):
        if any(word in detail for word in ("vacuumdb", "--host", "--port")):
            yield "unexpected-cluster-command"
        if "provider" not in detail:
            yield "unconfirmed-provider"
        return
    if not ordered(detail, "confirmed self-managed", "19", "--version", "HOST", "PORT"):
        yield "confirm-client-and-destination"
    if not ordered(detail, "once", STAGES, "first pass", FINAL):
        yield "two-explicit-endpoints"
    for token in ("--host", "--port", "vacuumdb", "--all"):
        if detail.count(token) != 2:
            yield "count-" + token
    if "every database" not in detail:
        yield "partial-completion"


def handoff(name, steps):
    cut, check = steps[5:]
    words = check["detail"]
    start = cut["detail"]
    if check["title"] != "After the upgrade" or check["owner"] != "operator":
        yield "task-owner-or-label"
    if not ordered(start, "Save", "recovery", "pg_sage does not run it", "traffic"):
        yield "preserve-operator-copy"
    if not words.startswith("Hold traffic") or "writer" not in words:
        yield "hold-and-verify-writer"
    if not ordered(words, "rebuild", "REFRESH COLLATION VERSION", "extension"):
        yield "prepare"
    if not ordered(words, "estimated", "actual", "copy", "plain EXPLAIN", "final target",
                   "before switching traffic"):
        yield "check-final-plan"
    if "EXPLAIN ANALYZE" in words or not all(x in words for x in ("error", "recovery")):
        yield "pause-on-failure"
    if name in ("logical", "blue") and not ordered(words, "representative data", "ANALYZE"):
        yield "receiver-timing"
    if name in ("physical", "default") and "Time both" not in start:
        yield "budget"
    yield from commands(name, words)


def examine(pg, data):
    if len(data) != 48:
        raise ValueError("expected six complete phases")
    issues = Counter()
    passed = controls = 0
    for i, row in enumerate(data):
        name = SEQUENCE[i % 8]
        if row["Want"]["Name"] != name:
            raise ValueError("plan order changed")
        if name == "future" or (name == "prior" and pg == 18):
            if row["Outcome"] != "invalid" or row["Steps"] is not None:
                raise ValueError("wrong refusal")
            controls += 1
            continue
        if row["Source"] != pg or row["Outcome"] != "plan" or len(row["Steps"]) != 7:
            raise ValueError("plan missing")
        if name == "prior":
            if row["Target"] != 18 or "to 18" not in row["Steps"][-1]["detail"]:
                raise ValueError("earlier target changed")
            controls += 1
            continue
        if row["Target"] != 19:
            raise ValueError("wrong target")
        defects = list(handoff(name, row["Steps"]))
        issues.update(defects)
        passed += not defects
    return dict(pg=pg, passed=passed, different=36 - passed, controls=controls, issues=issues)


def main():
    try:
        if len(sys.argv) != 2 or int(sys.argv[1]) not in range(14, 19):
            raise ValueError("expected one source major")
        data = [json.loads(s[len(PREFIX):]) for s in sys.stdin if s.startswith(PREFIX)]
        report = examine(int(sys.argv[1]), data)
    except (KeyError, ValueError, TypeError, AttributeError, RecursionError) as err:
        print("INCOMPLETE target checks", type(err).__name__)
        return 2
    print(json.dumps(report, sort_keys=True, separators=(",", ":")))
    return int(report["different"] != 0)


if __name__ == "__main__":
    sys.exit(main())
