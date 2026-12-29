"""Require exact operator guidance on each plan printed by the trial binary."""

import json
import sys

PREFIX = "GUIDELOG GUIDEDATA "
BEFORE = "Upgrade the copy, refresh its statistics, and compare your ten most used queries."
TOPIC = (
    "Compare pg_column_compression on stored, non-NULL column values. "
    "Check old values, INSERT ... SELECT copies and regenerated values. "
    "Copied values can retain their compression. A NULL result means uncompressed. "
    "Small values and EXTERNAL storage can explain it. For new input, check column overrides "
    "and run SHOW default_toast_compression in the writing session. "
    "PostgreSQL 19 defaults to lz4 when available, otherwise pglz."
)
REQUESTS = [
    ("physical", 19, "pg_upgrade"), ("default", 19, ""),
    ("logical", 19, "logical"), ("blue", 19, "blue_green"),
    ("prior", 18, "pg_upgrade"), ("future", 20, "pg_upgrade"),
]


def require(ok, label):
    if not ok:
        raise ValueError(label)


def assess(row, step, pg):
    stage = ("before", "between", "fallback")[step // 6]
    name, target, method = REQUESTS[step % 6]
    require(row["Request"] == dict(Name=name, Target=target, Method=method), "request")
    require(row["Major"] == pg and row["Stage"] == stage, "source observation")
    if not pg < target <= 19:
        require(row["Outcome"] == "invalid" and row["Steps"] is None, "invalid plan")
        return "refused"
    require(row["Outcome"] == "plan" and row["Source"] == pg, "source")
    require(row["Method"] == (method or "pg_upgrade") and row["Target"] == target, "target")
    steps = row["Steps"]
    require(len(steps) == 7, "checklist")
    for n, key in ((5, "rehearsal"), (6, "cutover")):
        item = steps[n - 1]
        require(item["order"] == n and item["step"] == key and item["owner"] == "operator",
                "operator step")
    if name in ("physical", "default"):
        return "correct" if steps[4]["detail"] == BEFORE + " " + TOPIC else "missing"
    require(steps[4]["detail"] == BEFORE, "unexpected change to control")
    return "control"


def main(lines, pg):
    require(14 <= pg <= 18, "source major")
    rows = [json.loads(line[len(PREFIX):]) for line in lines if line.startswith(PREFIX)]
    require(len(rows) == 18 and len({r["ID"] for r in rows}) == 1, "one complete trial")
    scores = [assess(r, i, pg) for i, r in enumerate(rows)]
    print(f"STORED advice PG{pg} source={rows[0]['ID']} "
          f"correct={scores.count('correct')} missing={scores.count('missing')} "
          f"controls={scores.count('control')} refused={scores.count('refused')}")
    return int("missing" in scores)


if __name__ == "__main__":
    try:
        sys.exit(main(sys.stdin, int(sys.argv[1])))
    except (IndexError, KeyError, TypeError, ValueError) as exc:
        sys.exit(f"STORED invalid trial {type(exc).__name__}")
