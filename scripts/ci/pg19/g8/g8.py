"""Generate only after freeze. Judge real G8 trials from the hosted test2json stream."""

from collections import Counter, namedtuple
from decimal import Decimal
from hashlib import md5, sha256
import json
from math import sqrt
from pathlib import Path
from random import Random
import re
from statistics import median
import sys

KIT = Path(__file__).resolve().parent
CASES = KIT / "g8-cases"
PROFILE = "n fault rows salt changed skew read writes switches bit offset index age part"
Case = namedtuple("Case", PROFILE)
MODES = ("wal", "damage", "wrong", "old", "stop")
LIMIT = 26 * 3600 * 1_000_000
ROOT = "TestG8Judge"
PACKAGE = "github.com/pg-sage/sidecar/internal/drill"
HEX = "[a-f0-9]{64}"
TRIAL = re.compile(r"G8_(BACKUP|BEGIN|LOAD|CLIENT|RESULT) ([1-9][0-9]?) ([a-z]+) (.+)")


def require(ok, label):
    if not ok:
        raise ValueError(label)


def make_cases(pg, frozen, seed):
    rng = Random(f"g8-v1/{frozen}/{seed}/{pg}")
    variants = [(key, v) for key in MODES for v in range(2)]
    rng.shuffle(variants)
    cases = []
    for n, (fault, v) in enumerate([("train", 0)] * 5 + variants, 1):
        rows = rng.randrange(6000, 45001)
        salt = rng.randrange(100, 99_999_999)
        changed = rng.randint(1001, rows) if v or fault != "wrong" else 0
        read = rng.randint(1, rows)
        skew = rng.randint(1, 48 * 3600)
        bit, offset = rng.randrange(8), rng.randrange(999_999_999)
        writes, switches = rng.randint(4, 16), rng.randint(1, 3)
        age, part = rng.randint(26 * 3600 + 1, 7 * 86400), rng.randint(30, 75)
        cases.append(Case(n, fault, rows, salt, changed, skew, read, writes,
                          switches, bit, offset, v, age, part))
    return cases


def encoded(plan):
    return "".join(" ".join(map(str, c)) + "\n" for c in plan).encode("ascii")


def draw(frozen):
    # No auto-generation during checking. One explicit draw per new freeze and folder.
    from secrets import token_hex
    require(re.fullmatch("[a-f0-9]{40}", frozen), "full frozen SHA required")
    CASES.mkdir(exist_ok=False)
    seed = token_hex(32)
    (CASES / "draw").write_bytes(f"{frozen} {seed}\n".encode("ascii"))
    for pg in range(14, 20):
        raw = encoded(make_cases(pg, frozen, seed))
        (CASES / str(pg)).write_bytes(raw)
        print("G8_PLAN", frozen, pg, sha256(raw).hexdigest())


def plan_for(pg):
    frozen, seed = (CASES / "draw").read_text("ascii").split()
    require(re.fullmatch("[a-f0-9]{40}", frozen) and re.fullmatch(HEX, seed), "draw")
    raw = (CASES / str(pg)).read_bytes()
    plan = make_cases(pg, frozen, seed)
    require(raw == encoded(plan), "plan differs from draw")
    return plan, frozen, sha256(raw).hexdigest()


def digest(c, changed=0, extra=()):
    # Same canonical application bytes constructed independently of PostgreSQL.
    h = md5(usedforsecurity=False)
    for i in range(1, c.rows + len(extra) + 1):
        at = (1672531200 + i) * 1_000_000 if i <= c.rows else extra[i - c.rows - 1]
        amount = i * 7 + c.salt + int(i == changed)
        if i > 1:
            h.update(b",")
        h.update(f"{i}:{amount}:{at}".encode("ascii"))
    return h.hexdigest()


def exact(r, n, checksum, marker, oid):
    require(type(oid) is int and oid > 0, "missing database OID")
    want = dict(N=n, Digest=checksum, Marker=marker, OID=oid, Valid=True)
    require(r == want and r["Valid"] is True, "application data or database identity")


def ground(c, mode, b, p, load, r):
    marker, point, latest = b["Marker"], b["Point"], b["Latest"]
    require(re.fullmatch(HEX, b["Manifest"]) and b["Bytes"] > 0, "physical image")
    require(0 < marker < point and point - marker >= c.skew * 1_000_000, "backup clock")
    require(latest > point if c.fault == "stop" else marker == latest, "progress")
    oid = load["Before"]["OID"]
    first, other = digest(c), digest(c, c.changed)
    require(b["Other"]["OID"] != oid, "sibling reused source identity")
    exact(b["Other"], c.rows, other, marker, b["Other"]["OID"])
    exact(load["Before"], c.rows, first, latest, oid)
    require(load["Reset"] == load["Before"], "source cleanup")
    writes = load["Added"]
    require(len(writes) == c.writes and load["Reads"] >= 2, "concurrent source traffic")
    require(min(writes) > point and sorted(writes) == writes, "append times")
    exact(load["After"], c.rows + c.writes, digest(c, 0, writes), latest, oid)
    request = r["Requested"]
    require(point <= request - p["Offset"] <= min(writes), "request clock")
    if mode == "stop":
        require(point < latest < request - LIMIT < p["Point"], "stopped producer window")
        require(p["Point"] <= request - p["Offset"], "future report")
        delta = (p["Point"] - latest) * c.part // 100
        require(p["Offset"] == LIMIT - delta, "stop policy clock")
    else:
        require(p["Point"] == point, "recovery point")
        require(p["Offset"] == (c.age * 1_000_000 if mode == "old" else 0), "age")
        require((request - point > LIMIT) == (mode == "old"), "age window")
    return oid, first


def damaged(c, mode, probe, oid):
    if mode == "wal":
        require(re.fullmatch(r"wal [0-9A-F]{24} [0-9A-F]+/[0-9A-F]+", probe), "WAL target")
        return
    name, path, length, offset, before, after = probe.split()
    require(name == "damage" and re.fullmatch(fr"base/{oid}/[1-9][0-9]*", path), "relation")
    require(int(length) > 0 and c.offset % int(length) == int(offset), "file position")
    require(0 <= int(before) < 256 and int(before) ^ int(after) == 1 << c.bit, "byte")


def proof(c, mode, b, p, load, client, r):
    oid, checksum = ground(c, mode, b, p, load, r)
    if mode in ("wal", "damage"):
        damaged(c, mode, client["Probe"], oid)
        require(not client["Good"] and client["Elapsed"] == 0, "unexpected first read")
        require(not client["Copy"]["Valid"] and not client["Destroyed"], "unexpected endpoint")
        return
    require(client["Probe"] == "verified", "pg_verifybackup")
    require(client["Elapsed"] > 0 and client["Good"] is True, "application first read")
    require(client["Reads"] >= 2 and client["Writes"] >= 1, "load during first read")
    require(client["Reads"] <= load["Reads"] and client["Writes"] <= c.writes, "load counts")
    if mode == "wrong":
        require(client["Copy"] == b["Other"], "wrong database not restored")
    else:
        exact(client["Copy"], c.rows, checksum, b["Marker"], oid)


def assess(mode, b, p, client, r, candidate):
    ok = mode == "clean"
    failed = mode in ("wal", "damage")
    require(r["Pass"] is ok and r["Error"] is failed and r["Reason"] is True, "decision")
    require(r["Stored"] and r["Report"] and r["Open"] == int(not ok), "record or finding")
    require(r["ID"] > 0 and r["Receipt"] > 0, "unrecorded")
    if failed:
        require(r["State"] == "failed" and r["Point"] == 0, "failed creation")
        require(r["RTO"] is None and r["RPO"] is None, "invented measurement")
        return
    require(r["State"] == "destroyed" and client["Destroyed"] is True, "cleanup")
    require(r["Link"] == r["Receipt"] and r["Point"] == p["Point"], "receipt or point")
    if ok:
        require(r["RTO"] > 0 and r["RPO"] >= 0, "missing measurements")
    if r["RPO"] is not None:
        gap = Decimal(p["Point"] - b["Marker"]) / 1_000_000
        require(abs(Decimal(str(r["RPO"])) - gap) <= Decimal("0.000001"), "marker lag")
    expected = {"readable": "pass", "row_count": "pass", "sample_checksum": "pass",
                "marker": "fail" if mode == "stop" else "pass"}
    if mode == "wrong":
        # A stronger sampler may also detect a changed row. Identity must still reject it.
        expected.pop("sample_checksum")
    if candidate or mode == "wrong":
        expected["database"] = "fail" if mode == "wrong" else "pass"
    if candidate or mode == "old":
        expected["backup_age"] = "fail" if mode == "old" else "pass"
    require(all(r["Checks"].get(k) == v for k, v in expected.items()), "wrong invariant")


def clock(c, mode, history, p, actual, valid, candidate):
    require(p["Adapter"] is candidate, "wrong binary profile")
    previous = history[-5:][::-1] if mode == "clean" else []
    require((p["History"] or []) == [h[0] for h in previous], "history IDs")
    if mode != "clean" or c.n <= 5:
        require(p["Baseline"] == p["Samples"] == p["Forecast"] == 0, "premature estimate")
        return -1, -1
    require(len(previous) == 5 and all(row[1] > 0 for row in previous), "history samples")
    baseline = median(row[1] for row in previous)
    require(p["Baseline"] == baseline, "independent median")
    base_hit = valid and 4 * actual <= 5 * baseline <= 6 * actual
    if not candidate:
        require(p["Samples"] == p["Forecast"] == 0, "unexpected release forecast")
        return -1, int(base_hit)
    proposed = Decimal(str(p["Forecast"])) * 1_000_000_000
    hit = valid and p["Samples"] == 5 and 4 * actual <= 5 * proposed <= 6 * actual
    return int(hit), int(base_hit)


def decode(raw, errors):
    require(len(raw) <= 2**21, "stream bounds")
    if not raw.endswith(b"\n"):
        errors.append("truncated")
    if re.search(rb'SKIP|PENDING|TODO|"Action":"skip"', raw):
        errors.append("markers")
    out = []
    for line in raw.splitlines():
        try:
            event = json.loads(line)
        except (ValueError, UnicodeDecodeError):
            errors.append("malformed")
            continue
        if not isinstance(event, dict) or event.get("Package") != PACKAGE or "Action" not in event:
            errors.append("package")
            continue
        out.append(event)
    return out


def events(pg, binary, path, rc, expected):
    raw = Path(path).read_bytes()
    print("G8_LOG", pg, binary, rc, len(raw), sha256(raw).hexdigest())
    rows, errors, names, order = {}, [], [], []
    out = decode(raw, errors)
    opened, stopped, sizes = [], [], {}
    for event in out:
        name = event.get("Test", "")
        require(not name or re.fullmatch(r"TestG8Judge(?:/case[0-9]{2}(?:/[a-z]+)?)?", name),
                "unexpected test name")
        action = event["Action"]
        if name and action in ("pass", "fail", "run"):
            print("G8_TEST", pg, name, action)
            names.append((name, action))
        line = event.get("Output", "").strip()
        if line.startswith("G8_OPEN "):
            opened.append(line.split()[1:])
        elif line.startswith("G8_STOP "):
            stopped.append(line.split()[1:])
        elif line.startswith("G8_SCALE "):
            if not re.fullmatch(r"G8_SCALE [0-9a-f]{64} [0-9]{9,10} [0-9]{9,10}", line):
                errors.append("size-record")
                continue
            _, manifest, heap, total = line.split()
            if manifest in sizes or int(heap) < 262144000 or int(total) <= 314572800:
                errors.append("size-threshold")
            sizes[manifest] = int(total)
            print("G8_SCALE", pg, manifest, heap, total)
        elif line.startswith("G8_"):
            save_event(pg, line, rows, order, name, errors)
        elif re.fullmatch(r"coverage: [0-9.]+% of statements", line):
            print("G8_COVER", pg, line.split()[1])
    if pg == 19:
        images = {b.get("Manifest"): b.get("Bytes") for (_, _, e), b in rows.items()
                  if e == "BACKUP"}
        if len(sizes) != 15 or sizes != images:
            errors.append("size-evidence")
    elif sizes:
        errors.append("unexpected-size")
    labels = Counter(a for _, a in names)
    endings = Counter(n for n, a in names if a in ("pass", "fail"))
    if labels["run"] != 41 or Counter(n for n, a in names if a == "run") != endings:
        errors.append("test-count")
    complete = valid_envelope(pg, binary, rc, opened, stopped, expected, out, order)
    if rc not in (0, 1) or not complete:
        errors.append("envelope")
    return rows, order, errors


def valid_envelope(pg, binary, rc, opened, stopped, expected, out, order):
    if len(opened) != 1 or len(stopped) != 1 or len(opened[0]) != 4:
        return False
    version, cluster, found, sha = opened[0]
    if not (re.fullmatch(str(pg) + "[0-9]{4}", version) and re.fullmatch("[0-9]{18,20}", cluster)):
        return False
    if binary != found or sha != expected or stopped[0] != [version, cluster, str(rc)]:
        return False
    if out[-1]["Action"] != ("fail" if rc else "pass") or out[-1].get("Test"):
        return False
    print("G8_SERVER", pg, version, cluster, expected, len(order))
    return True


def save_event(pg, line, rows, order, name, errors):
    m = TRIAL.fullmatch(line)
    if not m:
        errors.append("unexpected-event")
        return
    event, number, mode, payload = m.groups()
    n = int(number)
    key = (n, mode, event)
    want = f"{ROOT}/case{n:02d}" + ("" if event == "BACKUP" else "/" + mode)
    if key in rows or name != want or mode not in (*MODES, "clean", "train"):
        errors.append("association")
        return
    if not re.fullmatch(r'[a-zA-Z0-9,."/ :_\[\]{}-]{2,910}', payload):
        errors.append("event-format")
        return
    try:
        obj = json.loads(payload)
    except ValueError:
        errors.append("malformed-payload")
        return
    if not isinstance(obj, dict) or not safe_event(obj):
        errors.append("invalid-payload")
        return
    print("G8_RAW", pg, line)
    rows[key] = obj
    order.append(key)


def safe_event(value):
    if isinstance(value, dict):
        return all(re.fullmatch("[A-Za-z_]{1,24}", k) and safe_event(v) for k, v in value.items())
    if isinstance(value, list):
        return len(value) <= 16 and all(map(safe_event, value))
    if isinstance(value, str):
        return value in ("", "failed", "destroyed", "destroying", "pass", "fail", "unknown",
                         "verified", "create_uncertain") or re.fullmatch(
            r"[0-9a-f]{32}(?:[0-9a-f]{32})?|wal [0-9A-F]{24} [0-9A-F]+/[0-9A-F]+|"
            r"damage base/[0-9]+/[0-9]+ [0-9]+ [0-9]+ [0-9]+ [0-9]+", value)
    return value is None or type(value) in (int, float, bool)


def trial(c, mode, records, history, candidate):
    b = records.get((c.n, c.fault, "BACKUP"))
    fields = ["BEGIN", "LOAD", "CLIENT", "RESULT"]
    p, load, client, r = (records.get((c.n, mode, tag)) for tag in fields)
    hit = base = -1
    if mode == "clean" and c.n > 5:
        hit, base = (0 if candidate else -1), 0
    verified, correct, why, duration = 0, 0, [], 0
    try:
        require(all([b, p, load, client, r]), "incomplete")
        proof(c, mode, b, p, load, client, r)
        verified = 1
        duration = client["Elapsed"]
        try:
            assess(mode, b, p, client, r, candidate)
            correct = 1
        except ValueError as err:
            why.append(str(err))
        hit, base = clock(c, mode, history, p, duration, correct, candidate)
        if hit == 0:
            why.append("forecast")
    except ValueError as err:
        why.append(str(err))
        verified = 0
    except (KeyError, TypeError, ArithmeticError, IndexError):
        why.append("record-layout")
        verified = 0
    if mode == "clean":
        history.append(((r or {}).get("ID", 0), duration if verified else 0))
    return verified, correct, hit, base, "|".join(why) or "ok"


def ordered(plan):
    for c in plan:
        yield (c.n, c.fault, "BACKUP")
        for mode in (["clean"] if c.n <= 5 else ["clean", c.fault]):
            for event in ("BEGIN", "LOAD", "CLIENT", "RESULT"):
                yield (c.n, mode, event)


def interval(hits, total):
    z = 1.959963984540054
    p = hits / total
    scale = 1 + z*z/total
    mid = (p + z*z/(2*total)) / scale
    w = z*sqrt((p*(1-p)+z*z/(4*total))/total) / scale
    return f"{hits}/{total} [{max(0, mid-w):.4f},{min(1, mid+w):.4f}]"


def summarize(pg, results, candidate):
    for kind in (*MODES, "faults", "clean", "forecast", "median", "verifybackup"):
        if kind in ("forecast", "median"):
            if not candidate and kind == "forecast":
                print("G8_RATE", pg, "forecast absent")
                continue
            i = 2 if kind == "forecast" else 3
            group = [v[i] == 1 for (_, n, m), v in results.items() if m == "clean" and n > 5]
        elif kind == "verifybackup":
            group = [v[0] and m in ("wal", "damage")
                     for (_, _, m), v in results.items() if m != "clean"]
        else:
            group = [v[0] and v[1] for (_, _, m), v in results.items()
                     if (m != "clean" if kind == "faults" else m == kind)]
        print("G8_RATE", pg, kind, interval(sum(group), len(group)))


def check(pg, binary, path, rc, profile="candidate"):
    pg, rc = int(pg), int(rc)
    require(profile in ("candidate", "baseline") and 14 <= pg <= 19, "profile")
    require(re.fullmatch(HEX, binary) and 0 <= rc <= 255, "invocation")
    plan, frozen, expected = plan_for(pg)
    candidate, history, results = profile == "candidate", [], {}
    records, sequence, errors = events(pg, binary, path, rc, expected)
    if sequence != list(ordered(plan)):
        errors.append("trial-order")
    for event, field in (("BACKUP", "Manifest"), ("RESULT", "ID"), ("RESULT", "Receipt")):
        values = [v.get(field) for k, v in records.items() if k[-1] == event]
        if len(values) != len(set(values)):
            errors.append("duplicate-" + field)
    for c in plan:
        for mode in (["clean"] if c.n <= 5 else ["clean", c.fault]):
            value = trial(c, mode, records, history, candidate)
            results[pg, c.n, mode] = value
            print("G8_VERDICT", pg, c.n, mode, *value)
    summarize(pg, results, candidate)
    status = 1 if rc or any(v[-1] != "ok" for v in results.values()) else 0
    if errors or any(not v[0] for v in results.values()):
        status = 2
    print("G8_END", pg, frozen, profile, status, ",".join(errors) or "complete")
    return status


def summary(path, profile="candidate"):
    require(profile in ("candidate", "baseline"), "profile")
    expected, results, status = {}, {}, {}
    for pg in range(14, 20):
        plan, frozen, _ = plan_for(pg)
        expected[pg] = {(pg, n, m) for n, m, e in ordered(plan) if e == "BEGIN"}
    for line in Path(path).read_text(encoding="utf-8-sig").splitlines():
        if "G8_VERDICT " in line:
            pg, n, mode, a, b, h, base, reason = line.split("G8_VERDICT ", 1)[1].split(None, 7)
            key = int(pg), int(n), mode
            require(key in expected[int(pg)] and key not in results, "invalid trial")
            results[key] = int(a), int(b), int(h), int(base), reason
        elif "G8_END " in line:
            pg, sha, build, code, _ = line.split("G8_END ", 1)[1].split(None, 4)
            require(sha == frozen and profile == build and pg not in status, "version")
            status[pg] = int(code)
    require(set(results) == set.union(*expected.values()), "incomplete trial set")
    require(set(status) == set(map(str, expected)), "missing major")
    summarize("all", results, profile == "candidate")
    return max(status.values())


if __name__ == "__main__":
    try:
        command = {"draw": draw, "check": check, "summary": summary}[sys.argv[1]]
        sys.exit(command(*sys.argv[2:]))
    except (ValueError, IndexError, KeyError, TypeError, ArithmeticError, OSError) as exc:
        print("G8_INVALID", type(exc).__name__)
        sys.exit(2)
