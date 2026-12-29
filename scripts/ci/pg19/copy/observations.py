"""Grade the predictions against the retained source and the actual copy."""
import hashlib
import json
import re

RELEASE = "956ad67325442f3e8d7f98cd8a4fb750517a5dbe"
MODE = "standard_conforming_strings"
ESCAPE = "escape_string_warning"
ROWS = "|".join(f"{i}:" + "x" * (i % 7) + str(i) for i in range(1, 129))
DIGEST = hashlib.sha256(ROWS.encode("ascii")).hexdigest()
OBJECTS = {"before", "observed", "between", "target", "fallback",
           "candidate", "release", "temporary"}
SETTINGS = {"mode", "escape", "parallel", "mem"}
NUMBERS = {f"{p}_{q}" for p in ("check", "copy") for q in ("ms", "rc", "done")}
STRINGS = {"old_id", "new_id", "check_error", "copy_error"}
REQUIRED = STRINGS | NUMBERS | (OBJECTS - {"target", "temporary"})


def require(ok, reason):
    if not ok:
        raise ValueError(reason)


def cases(major):
    require(14 <= major <= 18, "unsupported source")
    parallel = "force_parallel_mode" if major < 16 else "debug_parallel_query"
    choices = [("work_mem", "8MB"), (MODE, "on"), (MODE, "off"),
               (ESCAPE, "on"), (ESCAPE, "off"), (parallel, "on")]
    result = [("none", "none", "none")]
    result.extend((scope, k, v) for scope in ("database", "routine") for k, v in choices)
    result.extend((scope, ESCAPE, "on") for scope in ("temp", "both"))
    return result


def unique_map(items):
    result = {}
    for k, value in items:
        require(k not in result, f"duplicate JSON field {k}")
        result[k] = value
    return result


def parse(text):
    data = {}
    for line in text.splitlines():
        require(line.startswith("OBS "), "unexpected output")
        key, sep, raw = line[4:].partition("=")
        require(sep and key not in data, f"missing delimiter or duplicate {key}")
        if key in OBJECTS:
            data[key] = json.loads(raw, object_pairs_hook=unique_map)
            require(isinstance(data[key], dict), f"expected object {key}")
        elif key in NUMBERS:
            require(re.fullmatch("[0-9]+", raw), f"invalid integer {key}")
            data[key] = int(raw)
        else:
            require(key in STRINGS, f"unexpected key {key}")
            data[key] = raw
    require(REQUIRED <= data.keys(), "missing observation")
    return data


def snapshot(row, cluster, major):
    require(row.get("id") == cluster, "wrong cluster")
    version = row.get("version")
    require(type(version) is int and version // 10000 == major, "wrong server version")
    require(row.get("db") == "astra_notes" and row.get("temp") == 0, "wrong database state")
    require(row.get("rows") == 128 and row.get("digest") == DIGEST, "row mismatch")
    require(row.get("answer") == 137, "wrong stored function result")
    require(all(isinstance(row.get(k), list) for k in ("dat", "fn")), "missing catalogs")
    require(SETTINGS <= row.keys(), "effective settings absent")
    inside = row.get("inside")
    require(isinstance(inside, dict) and SETTINGS <= inside.keys(), "missing in-body values")


def expected(case):
    scope, name, value = case
    evidence = [f"{name}={value}"]
    return (evidence if scope == "database" else [],
            evidence if scope in ("routine", "both") else [])


def effective(row, case):
    scope, name, value = case
    session = dict(mode="on", escape="on", mem="4096", parallel="off")
    if row["version"] // 10000 == 19:
        session["escape"] = None
    inside = session.copy()
    if scope not in ("none", "temp"):
        field = {MODE: "mode", ESCAPE: "escape", "work_mem": "mem"}.get(name, "parallel")
        inside[field] = "8192" if name == "work_mem" else value
        if scope == "database":
            session[field] = inside[field]
    return session == {k: row[k] for k in SETTINGS} and row["inside"] == inside


def source_check(data, case, major):
    for key in ("old_id", "new_id"):
        require(re.fullmatch("[1-9][0-9]{10,19}", data[key]), "missing cluster identifier")
    require(data["old_id"] != data["new_id"], "cluster IDs coincide")
    before = data["before"]
    snapshot(before, data["old_id"], major)
    require(expected(case) == (before["dat"], before["fn"]), "unexpected source definition")
    require(effective(before, case), "unexpected effective source setting")
    require(data["between"] == before, "source changed during pg_upgrade --check")
    require(data["observed"] == before, "source changed during planning")
    require(data["fallback"] == before, "retained source did not recover")


def identity(plan, pin, before, refused):
    require(isinstance(plan, dict), "incomplete plan")
    require(isinstance(plan.get("blockers"), dict) and isinstance(plan.get("check"), dict),
            "missing check or blocker section")
    require(plan.get("pin") == pin, "incorrect planner pin")
    require(plan.get("cluster") == before["id"], "planner reached wrong source")
    require(plan.get("version") == before["version"], "planner saw wrong version")
    require(plan.get("database") == before["db"], "planner used wrong database")
    elapsed = plan.get("elapsed_ns")
    require(type(elapsed) is int and elapsed > 0, "missing planner timing")
    require(plan.get("rejected") is refused and plan.get("brief_rejected") is refused,
            "target refusal mismatch")
    if refused:
        require(plan.get("target") == 0 and plan.get("checklist_steps") == 0 and
                not plan["check"].get("id") and not plan["blockers"].get("items"),
                "partial refusal")
        return
    require(plan.get("method") == "pg_upgrade" and plan.get("target") == 19 and
            plan.get("provider") == "self-managed", "wrong target")
    require(plan.get("checklist_steps") == 7, "operator checklist missing")
    c = plan["check"]
    require(c.get("id") == "U6" and c.get("status") in ("pass", "warn", "block", "unknown"),
            "missing setting verdict")
    require(isinstance(c.get("rows"), list) and type(c.get("total")) is int and
            c["total"] >= 0 and all(isinstance(r, dict) for r in c["rows"]) and
            isinstance(c.get("incomplete", False), bool) and isinstance(c.get("reason"), str),
            "unreadable setting evidence")
    items = plan["blockers"].get("items")
    require(isinstance(items, list) and all(isinstance(i, dict) and
            isinstance(i.get("check"), str) for i in items), "unreadable brief")
    unknown = plan["blockers"].get("unknown_checks", [])
    require(isinstance(unknown, list) and all(isinstance(i, str) for i in unknown),
            "invalid unknown checks")


def matching_command(sql, case):
    """Recognize SET in this fixture's generated DDL, never arbitrary SQL."""
    scope, setting, value = case
    stmt = " ".join(sql.split())
    if scope == "database":
        ddl = r'ALTER DATABASE "astra_notes" '
        end = r';'
    else:
        ddl = (r'(?:CREATE|ALTER) FUNCTION "public"\."measure"\(\) '
               r'(?:RETURNS (?:integer|TABLE\([a-zA-Z_, "]+\)) LANGUAGE "sql" )?')
        end = r'(?: AS .+)?;'
    clause = rf'SET "{re.escape(setting)}" (?:TO|=) \x27{re.escape(value)}\x27'
    return re.fullmatch(ddl + clause + end, stmt) is not None


def phase(data, case, name):
    code = data[name + "_rc"]
    done = data[name + "_done"]
    elapsed = data[name + "_ms"]
    require(type(elapsed) is int and elapsed > 0, f"invalid {name} timing")
    require(code in (0, 1) and done == int(code == 0), f"unfinished {name}")
    detail = data[name + "_error"]
    if not code:
        require(not detail, f"unexpected error during {name}")
        return True
    scope, setting, _ = case
    require(scope in ("database", "routine", "both"), "clean control failed")
    message, _, sql = detail.partition(" Command was:")
    strings_off = (name == "copy" and setting == MODE and case[2] == "off" and
                   message == "ERROR: non-standard string literals are not supported")
    named = message == f'ERROR: unrecognized configuration parameter "{setting}"'
    require(named or strings_off, "wrong setting or unsupported rejection diagnostic")
    if name == "copy":
        require(matching_command(sql, case), "missing or mismatched restore command")
    return False


def inspect_report(plan, case, refused, changed):
    check = plan["check"]
    blocked = check["status"] == "block"
    partial = check.get("incomplete", False) or check["status"] == "unknown"
    items = [e for e in plan["blockers"]["items"] if e["check"] == "U6"]
    unknown = "U6" in plan["blockers"].get("unknown_checks", [])
    issues = []
    if refused and not blocked:
        issues.append("missed_restore")
    if not refused and blocked:
        issues.append("copy_completed_despite_block" if changed else "false_block")
    if len(items) != int(blocked) or unknown != partial or any(
            e.get("total") != check["total"] or e.get("reason") != check.get("reason")
            for e in items):
        issues.append("brief_disagrees")
    if check["status"] in ("warn", "block") or check["total"] or check["rows"]:
        scope, name, value = case
        database = scope == "database"
        row = check["rows"][0] if len(check["rows"]) == 1 else {}
        if (check["status"] not in ("warn", "block") or check["total"] != 1 or
                scope not in ("routine", "database", "both") or
                row.get("name") != name or row.get("setting") != value or
                row.get("source") != ("database" if database else "routine") or
                row.get("object") != ("astra_notes" if database else "public.measure()") or
                not row.get("change") or name not in check.get("reason", "")):
            issues.append("wrong_setting_evidence")
    return issues, partial


def setting_result(plan):
    brief = plan["blockers"]
    check = plan["check"]
    return (check["status"], check["total"], check["rows"], check.get("incomplete", False),
            check.get("sqlstate"), [b.get("total") for b in brief["items"] if b["check"] == "U6"],
            "U6" in brief.get("unknown_checks", []))


def check_transient(data, case, pin):
    require(("temporary" in data) == (case[0] in ("temp", "both")), "temporary evidence")
    if "temporary" not in data:
        return []
    sessions = data["temporary"]
    owner = sessions.get("owner_pid")
    other = sessions.get("reader_pid")
    require(type(owner) is int and type(other) is int and owner != other
            and min(owner, other) > 0, "missing independent sessions")
    differs = False
    for source in ("own", "other"):
        plan = sessions.get(source)
        identity(plan, pin, data["before"], False)
        if setting_result(plan) != setting_result(data["candidate"]):
            differs = True
    return ["transient_risk"] if differs else []


def evaluate(major, case, pin, data):
    require(case in cases(major), "unknown observation case")
    require(REQUIRED <= data.keys(), "incomplete observation")
    source_check(data, case, major)
    identity(data["release"], RELEASE, data["before"], True)
    identity(data["candidate"], pin, data["before"], False)
    compatible = phase(data, case, "check")
    success = phase(data, case, "copy")
    require(("target" in data) == success, "target observation inconsistent with copy")
    changed = False
    if success:
        row = data["target"]
        snapshot(row, data["new_id"], 19)
        changed = (row["dat"], row["fn"]) != expected(case) or not effective(row, case)
    issues, uncertain = inspect_report(data["candidate"], case, not success, changed)
    issues += check_transient(data, case, pin)
    if changed:
        issues.append("transfer_changed")
    return dict(outcome="copied" if success else "restore_refused",
                candidate=data["candidate"]["check"]["status"],
                precheck="compatible" if compatible else "refused",
                uncertain=uncertain, fallback=True, issues=issues)
