# Command-line client

`pg_sage_sidecar` is also a small command-line client of a running
sidecar. The decision-loop commands (`plan`, `approve`, `apply`,
`explain`) call the sidecar's API; `ledger` and `doctor` read a database
directly. `config validate` checks a config file offline, and `config diff`
and `config export` read a running sidecar's settings. None of them changes a monitored database itself: an approval
goes through the sidecar's approval route, and so through the executor's
policy gate, trust, verification, rollback and audit, exactly as an
approval in the dashboard does.

## Recover local administrator access

Run `pg_sage reset-password` on the machine running the service, under
the same account and with the same startup options and environment. For
Docker use `docker exec pg_sage pg_sage reset-password`. When multiple
administrators qualify, add `--email owner@example.com`. Protect the
terminal output, which contains a one-time temporary password.

The command requires write access to the login database. It refuses
disabled or SSO accounts and never creates or promotes an account. A
successful reset ends existing sessions and records the reset in the audit
log. Sign in with the displayed password and choose a replacement.

`pg_sage doctor` uses the configured startup connection when given no
target. Specify `--pg-url` to select a particular database explicitly.

## Connecting

| Variable | Meaning |
|---|---|
| `SAGE_API_URL` (or `--url`) | The sidecar's API, for example `https://sage.example.com:8080`. Plain `http` is accepted only to `localhost` or a loopback address, so the token never crosses a network in clear. |
| `SAGE_API_TOKEN` (or `SAGE_API_TOKEN_FILE`) | A personal operator key from Agents → Personal keys. Read access covers inspection. Only a separately authorized operator key with the approve scope can approve. |

For a coding agent, use **Connect a coding agent** in Agents. Keep its key separate
from the personal key used for this CLI. New personal keys made in the browser
cannot be granted approval there. Use the in-app decision if your key cannot approve.

The token is sent only as `Authorization: Bearer`, never in a URL, and is
never printed: a sidecar message that repeats it is shown as `[redacted]`.
Each request has a 30 second timeout and names the surface
(`X-Sage-Surface: cli`), so a decision made here is recorded with
`decided_from=cli` in the access log and the decision-latency metric, and
with the token's owner as the approver.

Agent tokens are refused on every route the client calls; on the approve
route the refusal is `approval_reserved_for_humans` (agents can never
hold the approve scope). A token limited to some databases must name one
with `--database`. In a Databricks App the platform owns the
`Authorization` header, so these routes take a signed-in session only.

With `--json`, stdout holds exactly one JSON document (the sidecar's
answer), so a script can parse it; the approval card, the confirmation
prompt and progress lines go to stderr. The exit codes do not change.

## status

Run `pg_sage status --database orders` to see what needs attention. Without
`--database`, the command requests all databases visible to your personal
key. Use a specific database with a restricted key.

The first line is the Home summary. Each of the first four open issues
has its next step and a link to the evidence. Use `--json` for the
`GET /api/v1/home` response. Read `incomplete` before drawing a conclusion
from an empty list. A missing or stale check can hide other issues.

| Exit | Meaning |
|---|---|
| 0 | Watching or work to plan |
| 1 | Stopped, out of contact, incomplete, or unable to read the answer |
| 2 | Act now, including a known urgent issue during incomplete coverage |
| 3 | Sign in again or check key access |
| 64 | Check the command options |

For decisions waiting on a person, use `plan`. Its exit codes continue
to describe pending decisions. The text summary also shows the Home
sentence when the server provides one.

## plan

With no command, `plan` answers "what needs a person now?" for a terminal
or a CI job. It lists, in order:

1. the Inbox items waiting on a person (change approvals, plans, autonomy
   promotions, facts, runbook signatures, agent requests, policy
   exceptions);
2. the plans and changes due, which run without you: approved or running
   plans (the plan engine runs them step by step) and changes approved for
   their maintenance window;
3. held-back changes, each with the first failing link of its why-not
   chain.

If the Inbox could not read one of its sources and lists nothing, `plan`
cannot say nothing needs you, so it exits 1 and names the source.
`--json` prints the same as stable JSON (`needs_person`, `waiting`,
`due`, `held_back`).

```text
usage: pg_sage_sidecar plan [--database D] [--url U] [--json]
  With no command: list what needs a person now (Inbox items), the plans
  and changes due, and held-back changes with their first why-not link.
  Exit 0 nothing needs you, 2 something does, 1 error, 3 auth, 64 usage.
usage: pg_sage_sidecar plan <command> [flags]
  list    [--database D] [--status S] [--json]
  show    <id> [--database D] [--json]
  approve <id> --hash H (--all | --up-to N | --step N) [--database D] [--json]
  reject  <id> --reason R [--database D] [--json]
  resume  <id> --hash H [--database D] [--json]
  cancel  <id> [--reason R] [--database D] [--json]
SAGE_API_URL is the sidecar's API (https, or http to localhost);
SAGE_API_TOKEN is an operator API token (read scope to read, approve to decide).
```

Exit codes of the status form (2 is taken by "a person is needed", so a
CI gate never mistakes a typo for a pending approval):

| Exit | Meaning |
|---|---|
| 0 | Nothing needs you. |
| 1 | An error: the sidecar could not be reached or read, or an Inbox source failed. |
| 2 | Something needs a person. |
| 3 | The token was rejected, or lacks the read scope. |
| 64 | A usage error (an unknown flag, a missing value). |

The plan commands (`plan list`, `plan show`, `plan approve`, `plan
reject`, `plan resume`, `plan cancel`) are listed under the same usage and
keep their exit codes: 0 decided or read, 1 refused, 2 usage, 3 auth.

A CI job that waits for approvals:

```sh
pg_sage_sidecar plan --database orders
case $? in
  0) echo "nothing waiting" ;;
  2) echo "a person must decide first"; exit 1 ;;
  *) echo "could not ask pg_sage"; exit 1 ;;
esac
```

## approve

`approve <change-id>` prints the change's approval card: what it does,
its action, risk tier, SQL and card hash. With `--yes`, or after you type
the database name, it approves exactly that hash. If the change was edited
after it was shown, the sidecar refuses it: run `plan` again. The token
needs the approve scope.

A token approval is a remote approval, capped on the server like a chat
approval: a high-risk change, and any change above
`notification_policy.chat_approval_max_tier` (default `moderate`; `none`
refuses all), is refused with a link to approve it in pg_sage
(`#/inbox?kind=change_approval&queue=N`). A modified client cannot skip
the check. Two approvals of one change run it once; the second is told
it is no longer awaiting approval.

The CLI sends one approval with `wait=1`. If the change is still running after
a second, it shows the status URL and checks it once a second until the server
reports an outcome. Stopping the CLI stops those checks. The change can still
complete. Check the status URL or **Changes > In progress** and **History**
before trying again. With `--json`, progress goes to stderr and stdout receives
one JSON document when the outcome arrives.

`approve --plan <plan-id>` prints the plan and its plan hash and approves
every step, or steps 1 to N with `--up-to N` (from 1).

```text
usage: pg_sage_sidecar approve <change-id> [--yes] [--database D] [--url U]
       pg_sage_sidecar approve --plan <plan-id> [--up-to N] [--yes] [--database D] [--url U]
  Prints the approval card (or the plan) with its hash, then approves that
  hash after --yes or the typed database name. High-risk changes, and any
  above notification_policy.chat_approval_max_tier, are approved in pg_sage.
  Long changes are followed with read-only status checks. No second approval is sent.
  Exit 0 run or scheduled, 1 refused or unconfirmed, 2 usage, 3 auth.
```

Exit codes:

| Exit | Meaning |
|---|---|
| 0 | Approved (and run, or scheduled for its window). |
| 1 | Refused, failed or unconfirmed. Check the change before retrying. |
| 2 | A usage error (a missing or non-numeric id, an unknown flag, `--up-to 0`). |
| 3 | The token was rejected, lacks the approve scope, or is an agent token. |

## apply

`apply` adds no way to run a change. `apply --plan <plan-id>` resumes a
halted plan, bound to the plan hash it printed (an approved plan is
already run step by step). `apply <change-id>` reports an approved
change: outside its maintenance window it exits 1 and names the next
window and the why-not chain's window link; inside the window it says the
change is due, and the executor's own scheduler runs it.

```text
usage: pg_sage_sidecar apply <change-id> [--database D] [--url U] [--json]
       pg_sage_sidecar apply --plan <plan-id> [--yes] [--database D] [--url U]
  A change: says when the executor's scheduler runs it (exit 1 outside its
  window, naming the next one). A plan: resumes a halted plan after --yes
  or the typed database name; an approved plan already runs step by step.
  Exit 0 applied or due, 1 refused or not yet, 2 usage, 3 auth.
```

Exit codes:

| Exit | Meaning |
|---|---|
| 0 | Resumed, due, running or done. |
| 1 | Not yet (outside its window, awaiting approval) or refused. |
| 2 | A usage error. |
| 3 | The token was rejected or lacks a scope. |

## explain

`explain` prints the why-not chain from `GET /api/v1/whynot`: ten links,
from observing the database to the emergency stop, each with its status,
sentence and fix, and the first failing link. With only `--database` it
explains the whole database (why nothing has been proposed).

```text
usage: pg_sage_sidecar explain --database D [--finding N | --object S.T]
                               [--url U] [--json]
  Prints why pg_sage has not acted: the why-not chain's ten links, from
  observing the database to the emergency stop, with the first failing one.
  Exit 0 printed, 1 refused, 2 usage, 3 auth.
```

Exit codes:

| Exit | Meaning |
|---|---|
| 0 | The chain was printed. |
| 1 | The sidecar refused or could not be reached. |
| 2 | A usage error (no `--database`, both `--finding` and `--object`). |
| 3 | The token was rejected or lacks the read scope. |

## config

`config` checks a config file without starting the sidecar and shows what
a running sidecar's settings are as file YAML, so stored Settings
overrides (which win over the file) are visible and can be moved into the
file. Only an explicit `--write OUT` creates a file. These commands never change
the running service or the database.

```text
usage: pg_sage_sidecar config validate <file> [--next [--write OUT]]
       pg_sage_sidecar config diff <file> [--url URL]
       pg_sage_sidecar config export [--url URL] [--only-overrides]
```

`config validate <file>` loads the file as the sidecar would (the
environment overlay and `${NAME}` expansion included) and validates it,
offline: no database is opened and no sidecar is called. An invalid file
prints every unknown key, wrong type and out-of-range value with its key
path and line, for example `collector.batch_size (line 2): must be
1-1073741824, got 0`; a check across keys reports its first failure. An
empty file is valid and says that every setting is its default.

`pg_sage config validate --next FILE` shows which settings need attention
before an upgrade. Use `--write OUT` to write a new YAML file. An existing
destination returns 64. The copy can still contain credentials. Keep it private,
review any differences and run `pg_sage config validate OUT` before using it.
The copy drops obsolete settings, respects shorter clone lifetimes and retains
settings whose replacement depends on your deployment or a later release.

`config diff <file>` compares the file with the running sidecar's
effective settings (`GET /api/v1/config/global`, the keys Settings shows)
and prints each key where they part, with the file's value, the effective
value and its source: `stored override` (saved in Settings or `PUT
/api/v1/config/global`) or `env` (a `SAGE_*` variable, a flag or another
file on the sidecar's host). A stored override is listed even when it
equals the file, because it wins over every later edit of the file. A
secret prints as `<secret>`, with `(differs)` when it differs.

Both also take a GitOps directory ([`policy.directory`](gitops.md)) in
place of a file. `config validate <directory>` loads its `policy-sets/`,
`principals/` and `grants/` files offline and prints every problem with its
file and line (exit 2), or the counts and the directory hash.
`config diff <directory>` reads the running sidecar's last reconcile
(`GET /api/v1/gitops`): when the sidecar saw the same files (the same hash) it
prints the diff still to apply or waiting for a person (exit 2) or `no
differences` (exit 0); when the hashes differ it says the sidecar has not
reconciled these files yet (exit 2).

`config export` prints the effective settings as YAML a config file can
hold (`GET /api/v1/config/yaml`); `--only-overrides` prints only the keys a
stored override sets, `{}` when there is none. A secret is always written
as the `${NAME}` placeholder the loader expands from the environment (for
example `api_key: ${SAGE_LLM_API_KEY}`), never its value or a masked form.

`diff` and `export` connect as above with an operator token holding the
read scope, whose owner is an admin (the routes are admin-only). A token
limited to some databases is refused with `fleet_token_required`: these
settings are process-wide.

Exit codes:

| Exit | Meaning |
|---|---|
| 0 | `validate`: the file is valid. `diff`: no differences. `export`: printed. |
| 1 | The file could not be read (the OS error and path are printed), `diff` was given an invalid file, or the sidecar refused or could not be reached (its host is printed). |
| 2 | `validate`: the file is invalid. `diff`: the file and the running settings differ. |
| 3 | The token was rejected, lacks the read scope, its owner is not an admin, or it is limited to some databases. |
| 64 | A usage error. |

## ledger

`ledger` prints what pg_sage changed in one database over a window, one
line per change. It reads the database directly (no API token).

```text
usage: pg_sage ledger [--since 24h] [--database NAME]
           [--verdict V] [--limit N] [--json] [--dsn DSN]
Reads the pg_sage tables of one database: --dsn, else SAGE_HISTORY_MONITORED_DSN
(the monitored database), else SAGE_META_DB. --database names it in the output
(default: the DSN's database name).
```

Exit codes:

| Exit | Meaning |
|---|---|
| 0 | The ledger was read. |
| 2 | A usage error, or the database could not be read. |

## Check a source copy before upgrading to PostgreSQL 19

`pg_sage upgrade-copy` checks each database on an isolated, running, self-managed
PostgreSQL 14 through 18 source copy. Use this before a physical upgrade to 19.
A routine in a different database can stop the restore even after the vendor
check succeeds. The daily readiness page can show that a database still needs
inspection. This command reads the copy directly and leaves that page unchanged.

1. Keep the original and a tested way back. Start a separate copy with a private
   Unix socket, an empty `listen_addresses` and no application traffic. Hold its
   contents and settings steady. Run the command locally with existing access.
   Do not point it at production, a standby or an active fleet.
2. Use the socket directory and port of that copy. The example assumes a copy
   listening in `/tmp/upgrade-copy` on port 56078. The first database defaults to
   `postgres`. Supply `--database NAME` if the copy has no database named postgres.

```sh
pg_sage upgrade-copy --socket /tmp/upgrade-copy --port 56078 \
  --source-major 18 --stable-copy
```

3. Resolve every listed blocker on a disposable copy and rerun. If the report
   is incomplete, inspect the missing evidence before continuing. Never open a
   closed database on the original to satisfy the command. Interrupt with Ctrl+C.
   The command only reads catalogs and rolls back its snapshots.
4. Add `--runbook` to include shared settings and objects, text checks and a
   rehearsal plan. Review role defaults, access, replication, extensions and
   application behavior separately. Run `pg_upgrade --check`,
   then rehearse the actual copy upgrade. Verify the target and application
   before cutover. Restarting an old copy cannot recover new writes on the target.

The report includes three rehearsal checks for physical upgrades to PostgreSQL 19.
Use the same queries, parameters and data on both servers. Compare row results and
plans, time large queries, and check whether JIT is available and enabled. PostgreSQL
19 defaults JIT to off. Compare the compression of new TOAST values with copied rows.
The new default is lz4 where available, otherwise pglz. Check for column or session
overrides. Time parallel VACUUM if you use cost delay. Its workers and leader now
share a cost limit. These instructions in `rehearsal_checks` describe work on the
copy. The command never runs those workloads or changes settings.

If the scan is incomplete, the text report names each database in the opening
inventory and counts how many of its four local checks finished. A check can
finish and find a blocker. Even if every database shows four completed checks,
an interruption can prevent the closing inventory from confirming the same
server and database list. Repeat the full scan on an unchanged copy.

Use `--json` for the summary, per-database checks, exact totals and up to 50
examples per check. The `scope` field identifies the local checks and reminds
you to review shared objects, source files and target behavior separately.
Names can identify internal objects. Keep the report local.
The four checks cover database defaults, routine settings, casts between
`uuid` and `bytea`, and affected `btree_gist` network indexes. A clean scan
does not clear the upgrade. One finding can coexist with missing evidence.

The JSON field `blockers` counts findings from these four local checks.
Separately, `blocks_upgrade` marks a database whose state will stop
`pg_upgrade`. For example, a closed application database blocks the upgrade
and leaves its local checks incomplete, so the command returns 2. Keep
`template0` closed and investigate other closed or invalid databases on the copy.
If the inventory changes, `closing_conflicts` lists new state blockers separately.
The original results remain visible. Repeat the scan on an unchanged copy.

### Include the rehearsal plan

```sh
pg_sage upgrade-copy --socket /tmp/upgrade-copy --port 56078 \
  --source-major 18 --stable-copy --runbook --json
```

Start with `summary`. The runbook nests the four checks under `local`.
Use `shared` for names, encodings, startup settings and the source checksum
mode. The last check chooses the matching `initdb` option for a fresh target.
Use `text` to find collation changes and review stored results, partition
routing and searches per database. Check indirect and application-maintained
text separately. Some settings can hide the original startup value.

Follow `steps` on the same disposable copy you scanned. After restoring,
fixing or changing it, scan again and use the new report, including its
checksum option. The survey never starts an upgrade or switches traffic.
The `scan_ms` field times the survey. Measure the full upgrade separately.

Do not read affected tables until required rebuild scripts have finished.
Verify the target, then restart the unchanged source and repeat the checks
before accepting application writes. On a mismatch or missing verification,
keep traffic off, retain the evidence and investigate. Only the owner
switches traffic.

For a runbook, check `complete` even when `status` is `block`. Missing reads
and truncated examples make the plan incomplete. Resolve blockers, fill
gaps and review warnings before rehearsal. Some text comparisons require
an upgraded copy. A repeated source scan alone cannot complete those checks.
Compare the searches and partition routing in rehearsal and record the
results before considering cutover. The source report still returns 2.

| Exit | Meaning |
|---|---|
| 0 | No findings in the checks requested. |
| 1 | The report is complete and includes blockers. |
| 2 | Review a warning or fill an evidence gap. Confirmed findings remain visible. |
| 64 | The command needs different options. |
| 74 | Saving or printing the report failed. |

The command checks up to 256 databases, including `template1`, and omits
the stock closed `template0`. It compares the server identity and database
inventory at both ends. Reads use a separate read-only snapshot per database.
A change between snapshots may escape detection. Repeat on an unchanged copy.
The command allows three seconds to connect, five seconds per statement,
35 seconds per database and five minutes for the scan.

## doctor

`doctor` runs the read-only preflight against one database
(`--pg-url`, `--config`, `--json`, `--send-test`) and prints each check
with its fix. See the quickstart.

Exit codes:

| Exit | Meaning |
|---|---|
| 0 | No check failed. |
| 1 | A check failed. |
| 2 | A usage error. |

## Check the installation with doctor

Before you start pg_sage (and any time after), `doctor` checks the role you just made. It
runs read-only checks on one connection, executes nothing, and prints each result with a
fix you can copy:

```bash
pg_sage doctor --pg-url "postgres://sage_agent:YOUR_PASSWORD@db.example.com:5432/mydb?sslmode=require"
```

With the binary it is `pg_sage doctor --pg-url "..."`. It checks the connection, the
PostgreSQL version (14 to 19), the role's grants (each missing one with its exact
`GRANT`), `pg_stat_statements` and HypoPG, the provider, query text visibility, the
meta database's schema and the clock skew between this host and the server. Add
`--config sage.yaml` to also probe the model key, `--send-test` to send one test alert
through each channel in the `alerting:` block (PagerDuty included), and `--json` for the
report as JSON. It exits 0 when nothing failed, 1 when a check failed and 2 on a usage
error. The connection string is never printed, and passwords are masked. An admin can
read the same report for a monitored database from `GET /api/v1/doctor`
(`?database=<name>` in a fleet; `?probe_model=true` sends the model probe).
