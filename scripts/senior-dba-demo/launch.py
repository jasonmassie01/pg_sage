"""Run a temporary, isolated pg_sage demonstration on Windows Docker Desktop."""
import argparse
import http.client
import json
import os
from pathlib import Path
import re
import secrets
import shutil
import subprocess as sp
import sys
import time

from verify import DemoError, check_idle, request, require, verify_review, wait_for

HERE = Path(__file__).resolve().parent
RELEASE = "2.7.0"
# The release image by default. --image names a candidate such as 2.7.0-rc.8.00ff06648.
APP = "pg-sage-local:" + RELEASE
IMAGE = re.compile(r"pg-sage-local:" + re.escape(RELEASE) + r"(-[a-z0-9][a-z0-9.-]*[a-z0-9])?")
PG = "ghcr.io/jasonmassie01/pg_sage-ci-pgvector:0.8.2-pg17-r2"
EMAIL = "reviewer@example.invalid"
LABEL = "io.pg-sage.preview27.demo"
PIPE = "npipe:////./pipe/dockerDesktopLinuxEngine"
PREFIX = "sage27-demo-"

# Credentials travel on stdin, never docker arguments, files or inspect environment.
START_PG = """
read -r POSTGRES_PASSWORD
test -n "$POSTGRES_PASSWORD"
export POSTGRES_PASSWORD POSTGRES_DB=orders
exec docker-entrypoint.sh postgres -c listen_addresses=127.0.0.1 \
 -c shared_preload_libraries=pg_stat_statements,pg_hint_plan \
 -c pg_stat_statements.max=50000
"""
START_APP = """
read -r SAGE_PG_PASSWORD
read -r SAGE_BOOTSTRAP_ADMIN_PASSWORD
read -r SAGE_ENCRYPTION_KEY
test -n "$SAGE_PG_PASSWORD"
test -n "$SAGE_BOOTSTRAP_ADMIN_PASSWORD"
test -n "$SAGE_ENCRYPTION_KEY"
export SAGE_PG_PASSWORD SAGE_BOOTSTRAP_ADMIN_PASSWORD SAGE_ENCRYPTION_KEY
exec /usr/local/bin/sage-sidecar
"""


def docker(*args, data=None, optional=False):
    proc = sp.run(["docker", "--host", PIPE, *args], input=data, capture_output=True,
                  timeout=180, check=False)
    if proc.returncode:
        if optional:
            return ""
        raise DemoError("Local Docker operation failed (" + args[0] + ").")
    return proc.stdout.decode("utf8").strip()


def local_images():
    require(sys.platform == "win32" and shutil.which("docker"), "Use Windows Docker Desktop.")
    require(docker("info", "--format", "{{.OSType}}") == "linux", "Select Linux containers.")
    for image in (APP, PG):
        require(docker("image", "inspect", image, "--format", "{{.Id}}", optional=True),
                "Missing local image " + image + ". Load it or name another with --image.")
    app_identity()


def app_identity():
    # A tag can be moved to any image. Require the build labels to name the same release,
    # and the revision to match a commit suffix, so an older build is never run silently.
    raw = docker("image", "inspect", APP, "--format", "{{json .Config.Labels}}")
    try:
        labels = json.loads(raw)
    except ValueError:
        labels = None
    labels = labels if isinstance(labels, dict) else {}
    version = APP.partition(":")[2]
    revision = labels.get("org.opencontainers.image.revision")
    require(labels.get("org.opencontainers.image.version") == version,
            "Local image " + APP + " is not labeled as build " + version + ".")
    require(isinstance(revision, str) and re.fullmatch("[a-f0-9]{40}", revision),
            "Local image " + APP + " has no source revision label.")
    commit = re.search(r"\.([a-f0-9]{7,40})$", version)
    require(not commit or revision.startswith(commit.group(1)),
            "Local image " + APP + " was built from another revision.")


def tagged(tag):
    return LABEL + "=" + tag


def resources(kind, tag):
    args = ["ls", "--no-trunc", "--filter", "label=" + tagged(tag), "--format", "{{.ID}}"]
    if kind == "container":
        args.append("-a")
    ids = docker(kind, *args).splitlines()
    require(all(re.fullmatch("[a-f0-9]{64}", item) for item in ids),
            "Unexpected Docker resource ID.")
    return ids


def cleanup(tag):
    require(re.fullmatch("[0-9a-f]{20}", tag), "Invalid demo ID.")
    base = PREFIX + tag
    for suffix in ("-web", "-pg", "-net"):
        kind = "network" if suffix == "-net" else "container"
        name = base + suffix
        # Look up by the tag and immutable full Docker ID, never delete a reused name.
        for item in resources(kind, tag):
            fmt = "{{.Name}}"
            if docker(kind, "inspect", item, "--format", fmt).lstrip("/") != name:
                continue
            if kind == "container":
                docker("container", "rm", "-f", "-v", item)
            else:
                docker("network", "rm", item)
        # No custom volumes, no host mounts and no Docker prune.
    print("Removed temporary demo", tag, flush=True)


def create(tag, suffix, image, command, flags):
    item = docker("create", "--pull=never", "--interactive", "--log-driver=none",
                  "--name", PREFIX + tag + suffix, "--label", tagged(tag), *flags,
                  "--entrypoint", "/bin/sh", image, "-ec", command)
    require(re.fullmatch("[a-f0-9]{64}", item), "Docker did not return a container ID.")
    return item


def launch(item, lines, attached):
    proc = sp.Popen(["docker", "--host", PIPE, "start", "-ai", item],
                    stdin=sp.PIPE, stdout=sp.DEVNULL, stderr=sp.DEVNULL)
    attached.append(proc)
    with proc.stdin as pipe:
        pipe.write(("\n".join(lines) + "\n").encode("ascii"))


def published_port(pg):
    try:
        raw = docker("inspect", "--format", "{{json .NetworkSettings.Ports}}", pg)
        active = {k: v for k, v in json.loads(raw).items() if v is not None}
        require(set(active) == {"8080/tcp"} and len(active["8080/tcp"]) == 1,
                "Expected one published API port.")
        bind = active["8080/tcp"][0]
        require(bind["HostIp"] == "127.0.0.1" and bind["HostPort"].isdigit(),
                "Expected IPv4 loopback only.")
        port = int(bind["HostPort"])
        require(0 < port < 65536, "Expected a valid local port.")
        return port
    except (TypeError, KeyError, ValueError, AttributeError):
        raise DemoError("Unexpected local Docker port mapping.") from None


def start_db(tag, pw, attached):
    name = PREFIX + tag + "-net"
    # Docker internal networks suppress published ports, including loopback.
    # Use a dedicated bridge with one namespace and no outbound source NAT.
    opt = "com.docker.network.bridge."
    flags = {opt + "enable_ip_masquerade": "false", opt + "enable_icc": "false"}
    args = [arg for k, v in flags.items() for arg in ("--opt", k + "=" + v)]
    net = docker("network", "create", "--label", tagged(tag), *args, name)
    require(re.fullmatch("[a-f0-9]{64}", net), "Docker did not return a network ID.")
    options = json.loads(docker("network", "inspect", net, "--format", "{{json .Options}}"))
    require(isinstance(options, dict) and flags.items() <= options.items(),
            "Docker did not apply the bridge restrictions.")
    pg = create(tag, "-pg", PG, START_PG, [
        "--network", net, "-p", "127.0.0.1::8080",
        "--tmpfs", "/var/lib/postgresql/data:rw,mode=0700,size=1g",
    ])
    launch(pg, [pw], attached)
    wait_for(lambda: "accepting connections" in docker(
        "exec", pg, "pg_isready", "-U", "postgres", "-h", "127.0.0.1", optional=True),
        240, "The isolated PostgreSQL server was unable to start.")

    def query(sql):
        return docker("exec", "-i", pg, "psql", "-X", "-qAt", "-v", "ON_ERROR_STOP=1",
                      "-U", "postgres", "-d", "orders", data=sql.encode("utf8"))

    flags = query("""SELECT current_setting('shared_preload_libraries'),
 current_setting('pg_stat_statements.max'),current_database(),
 EXISTS(SELECT FROM pg_extension WHERE extname='pg_stat_statements')""")
    require(flags == "pg_stat_statements,pg_hint_plan|50000|orders|t",
            "PostgreSQL 17 preload or statement capacity did not match the demo.")
    return pg, query, published_port(pg)


def start_web(tag, pg, port, db_password, password, attached):
    app = create(tag, "-web", APP, START_APP, [
        "--network", "container:" + pg,
        "--tmpfs", "/var/lib/pg_sage:rw,uid=1000,gid=1000,mode=0700,size=64m",
        "-e", "SAGE_CONFIG_PATH=/tmp/demo.yaml", "-e", "SAGE_BOOTSTRAP_ADMIN_EMAIL=" + EMAIL,
    ])
    docker("cp", str(HERE / "demo.yaml"), app + ":/tmp/demo.yaml")
    key = secrets.token_hex(32)
    launch(app, [db_password, password, key], attached)
    wait_for(lambda: request(port, "/ready")[0] == 200, 300, "Local dashboard unavailable.")
    require(published_port(pg) == port, "Loopback mapping changed.")
    for item in (pg, app):
        fmt = "{{json .Config.Env}}"
        configured = docker("container", "inspect", item, "--format", fmt)
        require(all(secret not in configured for secret in (password, db_password, key)),
                "Unexpected credentials in Docker's stored environment.")


def helper(action, tag, data=b""):
    # PowerShell's STA process writes a temporary Windows clipboard object only on request.
    # Windows client editions default to Restricted, which blocks -File. Bypass applies to
    # this child process only, changes no saved setting and yields to Group Policy. It
    # adds no exposure: Python already runs this launcher's code without any such policy.
    exe = Path(os.environ["SystemRoot"]) / "System32/WindowsPowerShell/v1.0/powershell.exe"
    return sp.run([str(exe), "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass",
                   "-STA", "-File", str(HERE / "clipboard.ps1"), action, tag],
                  input=data, capture_output=True, timeout=15)


def clipboard(tag, password=None):
    command = "Copy" if password else "Clear"
    result = helper(command, tag, (password or "").encode("ascii"))
    require(result.returncode == 0, "Clipboard unavailable. Check local PowerShell policy.")


def clipboard_preflight():
    # The Check action builds the marked item in memory and never touches the clipboard.
    blocked = ("The clipboard helper cannot run. Group Policy may set the PowerShell "
               "execution policy here (see Get-ExecutionPolicy -List). Use --smoke "
               "without sign-in, or ask your administrator.")
    try:
        result = helper("Check", secrets.token_hex(10))
    except (OSError, KeyError, sp.SubprocessError):
        raise DemoError(blocked) from None
    require(result.returncode == 0, blocked)


def interact(port, tag, password):
    print(f"Open http://127.0.0.1:{port}/#/review?db=orders")
    print("Sign in as", EMAIL)
    print("C replaces the clipboard with this demo password.")
    print("X clears it only if still marked for this demo. Q quits without clipboard access.")
    copied = False
    while True:
        choice = input("C, X or Q > ").strip().lower()
        if choice == "q":
            if copied:
                print("Clipboard unchanged. The temporary login expires with this demo.")
            return
        if choice == "c":
            try:
                clipboard(tag, password)
            except (DemoError, OSError, sp.SubprocessError):
                print("Unable to copy. Check PowerShell policy and try C again or Q to quit.")
                continue
            copied = True
            print("Copied. Paste and decline password saving. Enter X to clear this item.")
        if choice == "x" and copied:
            try:
                clipboard(tag)
            except (DemoError, OSError, sp.SubprocessError):
                print("Unable to clear. Try X again or Q to quit without clearing.")
                continue
            copied = False
            print("Removed the demo item if it still occupied the clipboard.")
        elif choice == "x":
            print("Nothing to clear. No demo password was copied since the last clear.")
        elif choice != "c":
            print("Enter C, X or Q.")


def browser_check(port, password):
    data = {"email": EMAIL, "password": password, "port": port}
    env = os.environ.copy()
    for name in ("DEBUG", "NODE_DEBUG", "NODE_OPTIONS", "PWDEBUG", "PLAYWRIGHT_TRACE"):
        env.pop(name, None)
    proc = sp.run(["node", str(HERE / "browser-check.cjs")], env=env,
                  input=json.dumps(data).encode(), capture_output=True, timeout=180)
    require(proc.returncode != 2, "Chromium timed out waiting for the local UI.")
    require(proc.returncode == 0, "Chromium check failed. Verify the e2e setup and UI.")


def wait_for_window(query):
    # Start after bootstrap, using the same clock that supplies the synthetic buckets.
    raw = query("SELECT floor(extract(epoch FROM now()) % 3600)::int")
    require(raw.isdecimal() and 0 <= int(raw) < 3600, "Unexpected database clock.")
    second = int(raw)
    if second >= 3120:
        print("Waiting for the next UTC hour to keep both buckets current.", flush=True)
        time.sleep(3601 - second)


def down_command(tag):
    # Absolute, so it also works from the package root the packaged .cmd returns to.
    return 'python -B "' + str(HERE / "launch.py") + '" --down ' + tag


def shutdown(tag, attached):
    try:
        for attempt in range(3):
            try:
                cleanup(tag)
                return
            except (OSError, sp.SubprocessError, DemoError):
                if attempt == 2:
                    raise DemoError("Retry cleanup with " + down_command(tag)) from None
                time.sleep(2)
    finally:
        for process in attached:
            try:
                process.wait(timeout=15)
            except sp.TimeoutExpired:
                # This is our own attached Docker CLI client, never a named host process.
                process.kill()
                process.wait(timeout=15)


def run(smoke, browser=False):
    local_images()
    interactive = not (smoke or browser)
    if interactive:
        clipboard_preflight()
    tag = secrets.token_hex(10)
    require(not resources("container", tag) and not resources("network", tag),
            "Demo ID already exists. Run the launcher again.")
    print("Demo ID", tag, flush=True)
    print("Emergency cleanup command is", down_command(tag), flush=True)
    attached = []
    try:
        db_password, password = secrets.token_hex(24), secrets.token_hex(20)
        pg, query, port = start_db(tag, db_password, attached)
        print("CHECK-01 [PASS] Private PostgreSQL 17 and one loopback port.", flush=True)
        if interactive:
            # The analyzer's second pass, 900 s after the dashboard starts, resolves the
            # synthetic finding and ends approval. Start that clock after any rollover wait.
            wait_for_window(query)
        start_web(tag, pg, port, db_password, password, attached)
        print("CHECK-02 [PASS] Dashboard ready. Waiting for the scheduler.", flush=True)
        wait_for_window(query)
        query((HERE / "seed.sql").read_text(encoding="utf8"))
        verify_review(port, EMAIL, password, query)
        print("CHECK-03 [PASS] One pending review plan. No approval or action.", flush=True)
        if browser:
            browser_check(port, password)
            check_idle(query)
            print("CHECK-04 [PASS] Investigation link, latest review and pending plan.", flush=True)
        elif interactive:
            interact(port, tag, password)
    finally:
        shutdown(tag, attached)


def main():
    global APP
    parser = argparse.ArgumentParser(description=__doc__)
    modes = parser.add_mutually_exclusive_group(required=True)
    modes.add_argument("--start", action="store_true", help="Start and inspect a temporary demo")
    modes.add_argument("--smoke", action="store_true", help="Run through pending plan and remove")
    modes.add_argument("--browser-check", action="store_true",
                       help="Smoke check the temporary demo and sign into Chromium")
    modes.add_argument("--down", metavar="ID", help="Remove only the specified demo")
    modes.add_argument("--check", action="store_true",
                       help="Check local images and the clipboard helper without starting")
    parser.add_argument("--image", default=APP,
                        help="Local application image (default %(default)s)")
    args = parser.parse_args()
    if not IMAGE.fullmatch(args.image):
        parser.error("Expected a local image such as " + APP + " or " + APP + "-rc.8.00ff06648")
    APP = args.image
    if args.down is not None:
        require(re.fullmatch("[0-9a-f]{20}", args.down), "Invalid demo ID.")
        shutdown(args.down, [])
    elif args.check:
        local_images()
        clipboard_preflight()
        print("Both local Linux images are present and the clipboard helper runs.")
    else:
        run(args.smoke, args.browser_check)


if __name__ == "__main__":
    try:
        main()
    except (KeyboardInterrupt, EOFError):
        sys.exit("Demo stopped.")
    except DemoError as error:
        sys.exit(str(error))
    except (OSError, sp.SubprocessError, ValueError, KeyError, http.client.HTTPException) as error:
        sys.exit("Demo interrupted (" + type(error).__name__ + "). Check Docker Desktop.")
