"""Hosted transport only. Independent validation decides which observations count."""
import base64
import gzip
from hashlib import sha256
import json
from pathlib import Path
import re
import sys

PACKAGE = "github.com/pg-sage/sidecar/internal/migration"
NATIVE = "TestGrammarTransitions"
REVIEW = "TestGrammarLintTransitions"


def require(condition, reason):
    if not condition:
        raise ValueError(reason)


def transfer(major, raw, status):
    compressed = gzip.compress(raw, mtime=0)
    encoded = base64.b64encode(compressed).decode("ascii")
    parts = [encoded[i:i + 1750] for i in range(0, len(encoded), 1750)]
    require(len(parts) <= 180, "unexpected record volume")
    for number, payload in enumerate(parts, start=1):
        print("GRAMMAR_ZIP", major, number, payload)
    print("GRAMMAR_LOG", major, len(parts), len(raw), len(compressed), sha256(raw).hexdigest(),
          sha256(compressed).hexdigest(), status)


def checked(major, binary, raw):
    events = [json.loads(row) for row in raw.splitlines()]
    require(all(e["Package"] == PACKAGE and e.get("Test") in (None, REVIEW, NATIVE)
                for e in events), "unexpected package or test")
    actions = [(e["Action"], e.get("Test")) for e in events if e["Action"] != "output"]
    require(actions[0] == ("start", None) and actions[-1] == ("pass", None), "package failure")
    require(len(actions) == 6, "unexpected test count")
    for test in (NATIVE, REVIEW):
        require([a for a, t in actions if t == test] == ["run", "pass"], "individual failure")
    text = "".join(e.get("Output", "") for e in events)
    require(not re.search("SKIP|TODO|PENDING", text), "incomplete evidence")
    opened = re.findall(r"^GRAMMAR_OPEN (\d+) (\d+) ([a-f0-9]{64})$", text, re.M)
    require(len(opened) == 1, "server stamp")
    version, cluster, actual = opened[0]
    require(actual == binary and int(version) // 10000 == major, "wrong binary or server")
    require(text.count(f"GRAMMAR_STOP {version} {cluster}\n") == 1, "unverified stop")
    coverage = re.findall(r"^coverage: (\d+\.\d+)% of statements$", text, re.M)
    require(len(coverage) == 1, "missing coverage")
    require(text.count("GRAMMAR_TRANSITION ") == 66, "incomplete native results")
    require(text.count("GRAMMAR_LINT ") == 183, "incomplete paired results")
    print("GRAMMAR_CHECKED", major, version, cluster, len(events), coverage[0])


def main():
    major, binary, path, status = sys.argv[1:]
    raw = Path(path).read_bytes()
    require(0 < len(raw) < 2097152 and raw.endswith(b"\n"), "invalid log")
    transfer(int(major), raw, int(status))
    require(status == "0", "test failed")
    checked(int(major), binary, raw)


if __name__ == "__main__":
    main()
