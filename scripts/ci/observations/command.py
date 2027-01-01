"""Capture only the public static CLI report for a batch of proposed statements."""
from pathlib import Path
from tempfile import TemporaryDirectory
import json
import subprocess
import sys


# Text for the parser only. None of the statements are submitted to a server.
PROPOSALS = {
    "new_table": ("CREATE TABLE parcel_events (serial_no bigint, zone text);", {"safe"}),
    "validate": ("ALTER TABLE parcel_events VALIDATE CONSTRAINT present_zone;", {"review", "risky"}),
    "require": ("ALTER TABLE parcel_events ALTER COLUMN zone SET NOT NULL;", {"review", "risky"}),
    "rewrite": ("ALTER TABLE parcel_events ALTER COLUMN zone TYPE integer USING zone::integer;",
                {"review", "risky"}),
    "empty": ("", {"tool_error"}),
}
EXIT = {"safe": 0, "review": 1, "risky": 2, "tool_error": 3}


def read(exe, file, version, name, proposal):
    sql, expected = proposal
    file.write_text(sql, encoding="utf8")
    args = [exe, "lint-migration", "--static", "--pg-version", str(version),
            "--file", str(file), "--format", "json"]
    response = subprocess.run(args, capture_output=True, timeout=30, check=False)
    row = dict(major=version, name=name, code=response.returncode, ok=False)
    if response.returncode == 3:
        return dict(row, verdict="tool_error", ok="tool_error" in expected)
    try:
        data = json.loads(response.stdout)
    except (ValueError, UnicodeError):
        return dict(row, reason="invalid JSON report")
    if not isinstance(data, dict) or len(data.get("statements") or []) != 1:
        return dict(row, reason="invalid statement count")
    item = data["statements"][0]
    verdict = data.get("verdict")
    reason = bool(item.get("note") or item.get("annotations") or item.get("hazards"))
    ok = (verdict in expected and EXIT.get(verdict) == row["code"]
          and data.get("static") is True and data.get("pg_version") == version * 10000
          and item.get("verdict") == verdict and item.get("index") == 1
          and (verdict == "safe" or reason))
    return dict(row, verdict=verdict, target=data.get("pg_version"), reason=reason,
                static=data.get("static"), statement=item.get("verdict"), ok=ok)


def main():
    with TemporaryDirectory() as tmp:
        file = Path(tmp)/"proposed.sql"
        rows = [read(sys.argv[1], file, major, name, args)
                for major in range(14, 20) for name, args in PROPOSALS.items()]
    print("OBSERVED", len(rows), "EXPECTED", sum(r["ok"] for r in rows))
    Path(sys.argv[2]).write_text(json.dumps(rows, indent=2), encoding="utf8")
    if len(rows) != 30 or not all(r["ok"] for r in rows):
        raise SystemExit(1)


if __name__ == "__main__":
    main()
