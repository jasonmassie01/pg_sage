# Try a local Senior DBA review

This disposable preview gives you one pending plan to inspect. It seeds two synthetic
hourly measurements and two findings in **orders**. The real scheduler investigates a
2.5× increase in mean time, checks a candidate index against the catalog and requests
an independent decision. Neither the launcher nor its smoke check decides a plan.

## Start

Use Windows 11 with Docker Desktop in Linux mode, Python 3.10+ and Windows PowerShell.
Interactive sign-in runs `clipboard.ps1` with `-ExecutionPolicy Bypass` for that
PowerShell process only, so the default Restricted policy does not block it. No saved
setting changes, and a policy set by Group Policy still applies. Use `--smoke` for a
check without clipboard access.

### Build from a clean source checkout

If both images are already installed, skip to **Run the demo**. Otherwise, from the
repository root in PowerShell, build a local image labeled with the current commit.
Docker needs network access during this preparation step.

```powershell
$revision = git rev-parse HEAD
$version = "2.7.0-preview." + $revision.Substring(0, 9)
$image = "pg-sage-local:$version"
docker build --build-arg "VERSION=$version" --build-arg "COMMIT=$revision" `
  --label "org.opencontainers.image.version=$version" `
  --label "org.opencontainers.image.revision=$revision" -t $image ./sidecar
docker pull ghcr.io/jasonmassie01/pg_sage-ci-pgvector:0.8.2-pg17-r2
python -B scripts/senior-dba-demo/launch.py --image $image --check
python -B scripts/senior-dba-demo/launch.py --image $image --start
```

Once the terminal prints the demo address, continue with **Inspect the review** below.

### Run the demo

By default the launcher uses `pg-sage-local:2.7.0` and
`ghcr.io/jasonmassie01/pg_sage-ci-pgvector:0.8.2-pg17-r2`. Name a release candidate
with `--image`, for example `--image pg-sage-local:2.7.0-rc.8.00ff06648`. The launcher
refuses an application image whose `org.opencontainers.image.version` label differs
from its tag, or whose revision label does not start with the tag's commit suffix, so
a retagged older build never runs. It never downloads an image. To use an offline copy, load
the local image archive first. The `--check` option verifies both images and
runs the clipboard helper's check, which does not touch the clipboard. In a PowerShell
window, change to the directory containing this file and run

```powershell
python -B launch.py --check
python -B launch.py --start
```

Add the same `--image` option to every command when you use a candidate.

## Inspect the review

Keep that terminal open. Expect about two to three minutes for the first scheduled
review. On a busy machine the launcher allows four minutes for PostgreSQL startup,
five for dashboard startup, one for login and seven for the scheduler. In the last
eight minutes of a UTC hour, it waits for the next hour so both seeded buckets are
complete. With `--start` it waits before starting the dashboard, so the approval
window below is not cut short.
It prints the demo ID and an emergency teardown command before setup, then the
dashboard link with its randomly allocated loopback port when ready.

1. Open the printed URL in a private browser window to isolate loopback cookies.
   Use **reviewer@example.invalid** as your local sign-in.
2. Enter **C** in the terminal to copy a fresh, temporary password, then paste it
   into the login form. Decline password saving. Enter **X** to clear it. This
   only removes a clipboard item still marked for this demo. Enter **C** again
   if you need another copy of the same password.
3. Open **Review** for **orders**. Follow **Investigation link** to view a read-only
   record. Return using **Latest review**. Follow **View plan**. Read the comparison, exact
   target, recovery limits and guardrail. The query ID is `-9223372036854775807`.
4. Leave it pending, reject it with a reason, or approve it within about 15 minutes
   of `CHECK-02`. The analyzer's next pass then resolves the synthetic finding, and
   approval is refused even though the page can still show a later evidence expiry.
   The plan belongs only to the disposable database. Existing trust and
   policy checks still apply. The fixture uses observation mode. A decision is
   distinct from execution and verification. No benefit is implied.
5. Enter **Q** in the terminal to remove the demo. Quitting, interruptions and
   emergency cleanup leave your clipboard untouched. If you copied the password
   again after clearing it, enter **X** before quitting. **X** says when there is
   nothing to clear.

## Smoke check and cleanup

```powershell
python -B launch.py --smoke
```

The smoke check signs in, verifies the consumed trigger, the scoped API response,
an unexpired pending plan, the exact query ID, the bound revision and the absence
of approvals, queued work, execution attempts, action records and the new index.
It removes the fixture on exit and never writes to the clipboard.

If the terminal was forcibly closed or cleanup failed after three attempts, run the
printed cleanup command, or the following from this directory with the printed
20-character ID. Wait for Docker Desktop to become ready before retrying.

```powershell
python -B launch.py --down 'replace-with-printed-demo-id'
```

List these demo containers on the launcher's local Docker Desktop engine.

```powershell
$engine = 'npipe:////./pipe/dockerDesktopLinuxEngine'
docker --host $engine ps -a --filter label=io.pg-sage.preview27.demo
```

The ID sits between
`sage27-demo-` and `-pg` or `-web`. Teardown checks the instance tag and exact name
before deleting by immutable Docker ID. It never prunes shared resources.

## Automated verification

The Python unit tests use the standard library. They replace Docker, clipboard,
network and browser calls with controlled fixtures. Run from this directory.

```powershell
python -B -m unittest discover -v
```

For a real browser check use a repository checkout with Node.js, Playwright installed
in `e2e/node_modules`, and Playwright Chromium already available. From the repository
root, run

```powershell
python -B scripts/senior-dba-demo/launch.py --browser-check
```

This starts a fresh fixture, runs the smoke check and signs into headless Chromium
with the temporary password on a private pipe. It follows **Investigation link**,
checks the exact read-only response and returns through **Latest review**. It
opens the pending plan and verifies both query IDs and the approval control.
The browser check allows only loopback reads and login. It blocks automatic viewed
receipts, records no screenshots or tracing, and checks again for absence of
decisions, effects and receipts before cleanup. Both automated modes exit with
a nonzero status if a check fails.

## Scope

Only the API port is published, on IPv4 loopback. PostgreSQL listens on loopback
inside the shared container network namespace. Each launch has a separate bridge
with IP masquerading and inter-container forwarding disabled. Database and sidecar
data reside in temporary memory filesystems. No external model, clone provider,
real database or notification endpoint is configured. Do not enter real data.

Random credentials and the encryption key enter via process stdin. The launcher
does not print them, write a credentials file or store them in container definitions.
The password is available in memory while running. Copying it is optional and
replaces your clipboard. The clipboard helper requests exclusion from Windows
history and cloud sync. Other clipboard managers may still record copied text.
Use a trusted local Windows session. If Group Policy prevents the helper from
running, `--check` and `--start` stop before startup with that reason, and the smoke
check still works without clipboard access.
