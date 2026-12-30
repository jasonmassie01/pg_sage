"""Hosted pilot. Count every byte. Transport only validated synthetic JSONL envelopes."""

import base64
import gzip
import hashlib
import json
import math
import os
from pathlib import Path
import re
import selectors
import signal
import subprocess
import sys
import time

BASE = "pgvector/pgvector:pg19@sha256:" + (
    "982950097fbc56a7e66f3e2a064d767c7421bd58cf879d9ea1e4be403e2bb837"
)
HOME = "/var/lib/postgresql"
ENTRY = ["/usr/bin/env", "-i", "PATH=/usr/bin:/bin", "LC_ALL=C", "HOME=" + HOME,
         "/opt/native/nativecase"]
MOUNTS = {"/tmp": "rw,size=256m,mode=1777", HOME: "rw,size=768m,mode=1777"}
LIMITS = {"ReadonlyRootfs": True, "NetworkMode": "none", "Init": True, "Memory": 2147483648,
          "NanoCpus": 2000000000, "PidsLimit": 384, "ShmSize": 134217728,
           "Tmpfs": MOUNTS, "PublishAllPorts": False}
KEYS = set("case seq kind stage cell session begin_us end_us sqlstate error payload".split())
CAP = 2 * 1024 * 1024
ERRORS = (OSError, ValueError, KeyError, TypeError, RecursionError, subprocess.SubprocessError)
KIT = Path(__file__).parent


def require(ok):
    if not ok:
        raise ValueError("invalid or incomplete receipt")


def unique(items):
    obj = dict(items)
    require(len(items) == len(obj))
    return obj


def finite(text):
    value = float(text)
    require(math.isfinite(value))
    return value


def digest(data):
    return hashlib.sha256(data).hexdigest()


def compact(obj):
    return json.dumps(obj, sort_keys=True, ensure_ascii=True, separators=(",", ":"))


def docker(until, *args):
    remaining = min(5, until - time.monotonic())
    if remaining <= 0:
        raise TimeoutError()
    proc = subprocess.run(["docker", *args], check=True, timeout=remaining, start_new_session=True,
                          stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                          stderr=subprocess.DEVNULL)
    return proc.stdout.decode("utf-8").strip()


def inspect(until, what, ident, fields):
    parts = ["{{json ." + f + "}}" for f in fields]
    fmt = "[" + ",".join(parts) + "]"
    raw = docker(until, what, "inspect", "--format", fmt, ident)
    return dict(zip(fields, json.loads(raw), strict=True))


def build_info(job, m):
    image = job / "image"
    with (job / "build.log").open("rb") as f:
        matches = re.findall(rb"^#\d+ [0-9.]+ NATIVEBUILD (\S+) (.+)$", f.read(), re.M)
    facts = unique([(k.decode(), v.decode().strip()) for k, v in matches])
    for v in (str(m["major"]), "19"):
        require(facts["package-" + v].startswith(v + "."))
        for name in ("postgres", "initdb", "pg_ctl", "pg_controldata", "pg_upgrade"):
            require(facts[name + "-" + v].startswith(name + " (PostgreSQL) " + v + "."))
    files = ["nativecase", "api.test", "node", "browser.mjs", "assets.sha256"]
    for name in files:
        require(facts[name] == digest((image / name).read_bytes()))
    require(len(facts) == 20)
    m["build"] = facts
    tools = ["python", "docker", "go", "node", "npm", "playwright"]
    m["tools"] = {t: (job / t).read_text().strip() for t in tools}
    require(facts["playwright"] == m["tools"]["playwright"])
    require(facts["runtime"] == m["tools"]["node"] and facts["runtime"].startswith("v22."))
    paths = [KIT / t for t in ("entry.jsx", "browser.mjs", "host.py", "host.sh")]
    paths.extend(KIT.glob("*.go.txt"))
    paths.extend(KIT.parent.parent / t for t in ("brief-build.mjs", "brief-index.html"))
    paths.append(image / "Dockerfile")
    m["sources"] = {file.name: digest(file.read_bytes()) for file in paths}
    web = image / "site"
    site = {"/": web / "index.html"}
    site.update({"/assets/" + p.name: p for p in (web / "assets").iterdir()})
    site.update({"/" + t: image / t for t in ("api.test", "node")})
    m["files"] = {url: dict(bytes=p.stat().st_size, sha256=digest(p.read_bytes()))
                  for url, p in site.items()}
    require(len(compact(m)) < 124 * 1024)
    return {name: facts[name] for name in files}


def verify_image(job, m):
    require(re.fullmatch(r"sha256:[a-f0-9]{64}", m["image"]))
    pins = unique([line.split() for line in (job / "pins").read_text().splitlines()])
    require(pins == m["pins"])
    m["base_id"] = (job / "base-id").read_text().strip()
    require(re.fullmatch(r"sha256:[a-f0-9]{64}", m["base_id"]))
    binaries = build_info(job, m)
    fields = ["Id", "Config.Labels", "Config.Volumes", "Config.User", "Config.WorkingDir",
              "Config.Entrypoint"]
    image = inspect(time.monotonic() + 5, "image", m["image"], fields)
    labels = {"run": m["name"], "base": BASE, **pins, **binaries}
    m["labels"] = {"astra." + k: v for k, v in labels.items()}
    require(m["labels"].items() <= image["Config.Labels"].items())
    require(image["Id"] == m["image"] and image["Config.Volumes"] == {HOME: {}})
    require(image["Config.User"] == "postgres" and image["Config.WorkingDir"] == HOME)
    require(image["Config.Entrypoint"] == ENTRY)


def verify_container(until, m):
    fields = ["Id", "Name", "Image", "Config.Labels", "Config.User", "Config.WorkingDir",
              "Config.Entrypoint", "Config.Cmd", "State.Status", "Mounts"]
    fields.extend("HostConfig." + key for key in [*LIMITS, "Binds", "PortBindings"])
    obj = inspect(until, "container", m["container"], fields)
    require(obj["Id"] == m["container"] and obj["Name"] == "/" + m["name"])
    require(obj["Image"] == m["image"] and m["labels"].items() <= obj["Config.Labels"].items())
    require(obj["Config.User"] == "postgres" and obj["Config.WorkingDir"] == HOME)
    require(obj["Config.Entrypoint"] + obj["Config.Cmd"] == m["argv"])
    require(obj["State.Status"] == "created")
    limits = {k: obj["HostConfig." + k] for k in LIMITS}
    require(compact(limits) == compact(LIMITS))
    require(not obj["HostConfig.Binds"] and not obj["HostConfig.PortBindings"])
    mounts = [(entry["Destination"], entry["Type"]) for entry in obj["Mounts"]]
    require(len(mounts) == len(dict(mounts)))
    require(not mounts or dict(mounts).keys() == MOUNTS.keys())
    require(all(path in MOUNTS and kind == "tmpfs" for path, kind in mounts))
    m.update(limits=limits, mounts=mounts, user="postgres", cwd=HOME)


class Stream:
    def __init__(self, m, job):
        self.m = m
        self.marker = job / "interrupted"
        self.stop = False
        self.raw = bytearray()
        self.pending = bytearray()
        self.hash = hashlib.sha256()
        self.invalid = False
        self.count = 0
        self.size = 0
        self.finish = None

    def interrupt(self, _signum, _frame):
        self.stop = True

    def cancelled(self):
        return self.stop or self.marker.is_file()

    def event(self, line, us):
        obj = json.loads(line.decode(), object_pairs_hook=unique, parse_constant=finite,
                         parse_float=finite)
        require(type(obj) is dict and obj.keys() == KEYS and obj["case"] == self.m["case"])
        require(type(obj["seq"]) is int and obj["seq"] == self.count + 1)
        strings = ("kind", "stage", "cell", "session", "sqlstate", "error")
        require(all(type(obj[key]) is str for key in strings))
        require(type(obj["payload"]) is dict and obj["kind"] and obj["stage"])
        require(not obj["sqlstate"] or re.fullmatch("[0-9A-Z]{5}", obj["sqlstate"]))
        require(type(obj["begin_us"]) is int and type(obj["end_us"]) is int)
        require(0 <= obj["begin_us"] <= obj["end_us"] <= 200_000_000)
        require(self.finish is None and (obj["kind"] == "begin") == (self.count == 0))
        times = self.m["us"]
        if not self.count:
            times["begin"] = us
        if obj["kind"] == "recovery":
            require("recovery" not in times and obj["stage"] == "fallback")
            times["recovery"] = us
            self.m["recovery_begin_us"] = obj["begin_us"]
        if obj["kind"] == "finish":
            times["finish"] = us
            self.finish = obj["payload"]
            self.m["finish_end_us"] = obj["end_us"]
        self.raw.extend(line)
        self.count += 1
        require("recovery" in times or len(self.raw) <= CAP - 131072)

    def feed(self, block, us):
        self.hash.update(block)
        self.size += len(block)
        if self.invalid:
            return
        self.pending.extend(block)
        try:
            while b"\n" in self.pending:
                n = self.pending.index(10) + 1
                require(n <= 65536 and len(self.raw) + n <= CAP)
                self.event(self.pending[:n], us)
                del self.pending[:n]
            require(len(self.pending) < 65536 and self.size <= CAP)
        except (ValueError, TypeError, RecursionError):
            self.invalid = True

    def seal(self):
        self.m.update(events=self.count, stdout_bytes=self.size,
                      stdout_sha256=self.hash.hexdigest(), bytes=len(self.raw),
                      sha256=digest(self.raw))
        if self.invalid or self.pending or self.size != len(self.raw):
            self.m["errors"].append("partial_stream")


def mark(m, key):
    m["us"][key] = elapsed(m)


def elapsed(m):
    return int((time.monotonic() - m["origin"]) * 1_000_000)


def create(job, m):
    args = ["create", "--pull=never", "--cidfile", str(job / "cid"), "--name", m["name"],
            "--label", m["label"], "--network", "none", "--init", "--read-only",
            "--memory=2g", "--cpus=2", "--pids-limit=384", "--shm-size=128m",
            "--log-driver=none"]
    for path, options in MOUNTS.items():
        args.extend(["--tmpfs", path + ":" + options])
    m["origin"] = time.monotonic()
    m["us"]["create"] = 0
    until = m["origin"] + 5
    cid = docker(until, *args, m["image"], *m["argv"][len(ENTRY):])
    require(re.fullmatch("[a-f0-9]{64}", cid))
    require((job / "cid").read_text().strip() == cid)
    m["container"] = cid
    mark(m, "created")
    verify_container(until, m)
    mark(m, "inspected")
    require(time.monotonic() < until)


def owned(until, m):
    cid = m["container"]
    require(re.fullmatch("[a-f0-9]{64}", cid))
    fields = ["Id", "Name", "Image", "Config.Labels", "State.Status"]
    obj = inspect(until, "container", cid, fields)
    require(obj["Id"] == cid and obj["Name"] == "/" + m["name"])
    require(obj["Image"] == m["image"] and obj["Config.Labels"]["astra.run"] == m["name"])
    return cid, obj["State.Status"]


def deadline(m):
    times = m["us"]
    earliest = min(times.get("term", 145_000_000), times.get("recovery", 145_000_000))
    return m["origin"] + earliest / 1_000_000 + 55


def watch(m, stream):
    times = m["us"]
    us = elapsed(m)
    if time.monotonic() >= deadline(m):
        m["timeout"] = True
        raise TimeoutError()
    if "term" in times or stream.finish is not None:
        return
    late = times.get("begin", us) > 5_000_000 or times.get("recovery", us) > 145_000_000
    cancel = stream.cancelled() and "begin" in times
    if not (late or stream.invalid or cancel):
        return
    m["timeout"] = late
    if late or stream.invalid:
        reason = "watchdog" if late else "invalid_line"
        if reason not in m["errors"]:
            m["errors"].append(reason)
    until = min(deadline(m), time.monotonic() + 2)
    cid, status = owned(until, m)
    require(status in ("running", "exited"))
    if status == "running":
        mark(m, "term")
        try:
            docker(until, "container", "kill", "--signal", "TERM", cid)
        except ERRORS as exc:
            m["errors"].append("term_" + type(exc).__name__)


def capture(m, stream, proc):
    with selectors.DefaultSelector() as sel:
        sel.register(proc.stdout, selectors.EVENT_READ)
        while True:
            watch(m, stream)
            if not sel.select(min(0.02, max(0, deadline(m) - time.monotonic()))):
                continue
            block = os.read(proc.stdout.fileno(), 16384)
            if not block:
                break
            stream.feed(block, elapsed(m))
    m["attach_rc"] = proc.wait(timeout=max(0, min(1, deadline(m) - time.monotonic())))
    mark(m, "exit")
    watch(m, stream)
    fields = ["State.ExitCode", "State.Status", "State.OOMKilled", "State.Dead"]
    state = inspect(m["origin"] + 202, "container", m["container"], fields)
    m["state"] = state
    require(state["State.Status"] == "exited" and not state["State.OOMKilled"])
    require(not state["State.Dead"])
    m["driver_rc"] = state["State.ExitCode"]
    require(m["driver_rc"] == m["attach_rc"])


def attach(m, stream):
    mark(m, "attach")
    proc = subprocess.Popen(["docker", "start", "-a", m["container"]],
                            stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                            stderr=subprocess.DEVNULL, bufsize=0, start_new_session=True)
    try:
        capture(m, stream, proc)
    finally:
        proc.stdout.close()
        if proc.poll() is None:
            proc.kill()  # This is our local Docker CLI. Retirement verifies its container.
            proc.wait(timeout=0.25)


def discover(m, until):
    # No authoritative id unless create stdout and cidfile agreed. Allow delayed creation.
    end = min(until, time.monotonic() + 1.5)
    while time.monotonic() < end:
        found = docker(until, "container", "ls", "-aq", "--no-trunc", "--filter",
                       "label=" + m["label"]).splitlines()
        require(len(found) <= 1)
        if found:
            require(re.fullmatch("[a-f0-9]{64}", found[0]))
            m["container"] = found[0]
            return
        time.sleep(max(0, min(0.1, end - time.monotonic())))


def retire(m, until):
    if not m.get("container") and "create" in m["us"]:
        discover(m, until)
    if m.get("container"):
        cid, status = owned(until, m)
        args = ["container", "rm"]
        if status not in ("created", "exited"):
            args.append("--force")
            m["forced"] = True
        require(docker(until, *args, cid) == cid)
        m["removed"] = True
        mark(m, "retired")


def remove_image(m, until):
    iid = m["image"]
    require(re.fullmatch(r"sha256:[a-f0-9]{64}", iid))
    obj = inspect(until, "image", iid, ["Id", "Config.Labels"])
    require(obj["Id"] == iid and obj["Config.Labels"]["astra.run"] == m["name"])
    docker(until, "image", "rm", "--no-prune", iid)
    m["image_removed"] = True
    mark(m, "image_removed")


def sweep(m, until):
    for what in ("container", "image"):
        lines = docker(until, what, "ls", "-aq", "--no-trunc", "--filter", "label=" + m["label"])
        ids = lines.splitlines()
        m[what + "_remaining"] = ids
        if ids:
            m["errors"].append(what + "_remaining")
    mark(m, "sweep")
    require(m["us"]["sweep"] <= 210_000_000)


def cleanup(m):
    until = min(m["origin"] + 210, time.monotonic() + 10)
    for step in ("retire", "image", "sweep"):
        try:
            if step == "retire":
                retire(m, until)
            elif step == "image":
                remove_image(m, until)
            else:
                sweep(m, until)
        except ERRORS as exc:
            m["errors"].append(step + "_" + type(exc).__name__)


def result(m, stream):
    times = m["us"]
    end = stream.finish or {}
    rc = m.get("driver_rc")
    m["fallback"] = end.get("fallback") is True
    expected = {0: "ok"}
    if "begin" not in times or times["begin"] > 5_000_000:
        m["errors"].append("begin")
    if "recovery" not in times or times["recovery"] > 145_000_000:
        m["errors"].append("recovery")
    elif not 0 <= m.get("finish_end_us", -1) - m["recovery_begin_us"] <= 55_000_000:
        m["errors"].append("recovery_duration")
    if "exit" not in times or times["exit"] > 200_000_000:
        m["errors"].append("exit")
    if not m["fallback"] or rc not in expected or end.get("status") != expected.get(rc):
        m["errors"].append("outcome")
    if not (m["removed"] and m["image_removed"]) or m["forced"] or m["timeout"]:
        m["errors"].append("incomplete")
    m["status"] = "unsafe" if m["errors"] else expected[rc]
    return 1 if m["errors"] else rc


def emit(tag, arm, raw):
    zipped = gzip.compress(raw, compresslevel=6, mtime=0)
    b64 = base64.b64encode(zipped).decode("ascii")
    count = 0
    for start in range(0, len(b64), 2048):
        count += 1
        print(tag, arm, count, b64[start:start + 2048])
    return dict(bytes=len(raw), sha256=digest(raw), gzip_bytes=len(zipped),
                gzip_sha256=digest(zipped), chunks=count)


def publish(stream, m):
    del m["origin"]
    summary = {k: m[k] for k in ("schema", "case", "major", "run", "attempt", "arm",
                                 "status", "errors", "fallback", "pins")}
    summary["events"] = emit("NATIVEZIP", m["case"], stream.raw)
    summary["manifest"] = emit("NATIVEMETA", m["case"], compact(m).encode("ascii"))
    print("NATIVESUM", m["case"], compact(summary), flush=True)


def execute(job, m):
    stream = Stream(m, job)
    signal.signal(signal.SIGTERM, stream.interrupt)
    signal.signal(signal.SIGINT, stream.interrupt)
    phase = "build"
    try:
        m["image"] = (job / "iid").read_text().strip()
        verify_image(job, m)
        if stream.cancelled():
            raise InterruptedError()
        phase = "create"
        create(job, m)
        if stream.cancelled():
            raise InterruptedError()
        phase = "attach"
        attach(m, stream)
    except ERRORS as exc:
        if isinstance(exc, (TimeoutError, subprocess.TimeoutExpired)):
            m["timeout"] = True
        m["errors"].append(phase + "_" + type(exc).__name__)
    finally:
        cleanup(m)
        stream.seal()
    if stream.cancelled():
        m["errors"].append("interrupted")
    code = result(m, stream)
    publish(stream, m)
    return code


def main():
    env = os.environ
    require(env["GITHUB_ACTIONS"] == "true" and env["RUNNER_ENVIRONMENT"] == "github-hosted")
    require(env["GITHUB_REPOSITORY"] == "jasonmassie01/pg_sage")
    require(env["GITHUB_EVENT_NAME"] == "push")
    require(env["GITHUB_REF"] == "refs/heads/codex/pg19-move-c1")
    arm, major = "native", env["PG_MAJOR"]
    require(major in ("14", "15", "16", "17", "18"))
    run, attempt = env["GITHUB_RUN_ID"], env["GITHUB_RUN_ATTEMPT"]
    require(re.fullmatch("[1-9][0-9]{0,19}", run) and re.fullmatch("[1-9][0-9]{0,4}", attempt))
    candidate = env["GITHUB_SHA"]
    require(re.fullmatch("[0-9a-f]{40}", candidate))
    case = f"pg{major}-{arm}-{run}-{attempt}"
    name = "astra-native-" + case
    job = Path(sys.argv[1])
    require(job == Path(env["RUNNER_TEMP"]) / name)
    pins = dict(candidate=candidate, input="8b9a260728fd00fc7dcc970fa99af1e421cad83d",
                templates="8e4b60ae935d954e66c458b88ce1663f1a264643")
    m = dict(schema="native.v1", case=case, name=name, label="astra.run=" + name,
             pins=pins, base=BASE,
             run=run, attempt=attempt, major=int(major), arm=arm, origin=time.monotonic(),
             argv=ENTRY + [major, arm, candidate, run, attempt], us={}, errors=[], timeout=False,
             removed=False, image_removed=False, forced=False)
    return execute(job, m)


if __name__ == "__main__":
    sys.exit(main())
