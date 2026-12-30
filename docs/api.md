# HTTP API

The dashboard and the CLI use the JSON API under `/api/v1`. Every route needs a
signed-in user (or, in a Databricks App, the platform identity); the role gates
are viewer, operator and admin. This page documents the routes that span
pg_sage's features. Each feature's own page documents its routes.

For an admin reviewing an agent-created database, the
[observe-only coverage read](observe-coverage.md) returns exact registration
links, the latest visits, unresolved exposure evidence and expiry decisions.
The same page describes the registration precondition for Adopt and Extend.

## `GET /api/v1/databases`

The fleet summary covers the databases visible to the caller. Each published member
has an opaque `registration_key`. A restart or republication rotates that key even
if `name` and `database_id` stay the same. Before a [reviewed resume](emergency-resume.md),
read the current registration and stop state. A changed key requires a new review.
When `summary.partial` is true, grants hide other members. Pick a single database for a
stop or resume. An administrator can lift a fleet stop.
For an unusable name, [repair the alias by registration ID](database-aliases.md).

## Editing a registration

For `PUT /api/v1/databases/managed/{id}`, the dashboard sends the original connection in
`was` alongside its edits. Include `name`, `host`, `port`, `database_name` and `username`
from the record you reviewed. A mismatch returns HTTP 409 `target_changed` before the
handler saves the edit. Refresh and review the new target before submitting again.
Existing clients may omit `was`. Alias repair has its own required preconditions.

## Deciding an agent request

Read `GET /api/v1/agents/{id}/grant-requests?database=shop`. Each item includes a
`request_hash`. Send that exact value with `database` to
`POST /api/v1/agents/{id}/grant-requests/{request}/approve` or the matching `/deny`
endpoint. Missing hashes return HTTP 422 `invalid_arguments`. A changed request or
another database's hash returns HTTP 409 `request_changed` without deciding the
request. Reload and review the current request before trying again. See
[agent governance](agent-governance.md) for permissions and the approval window.

## Inbox

A person who must decide something finds every waiting decision in one list:
the inbox. It reads eight sources across every database the caller may read:

| Kind | What waits | Decided on (Href) | Who decides |
|---|---|---|---|
| `change_approval` | A pending, unexpired action in the approval queue | `#/actions?tab=pending&queue=<id>&database=<db>` | operator |
| `plan_approval` | A plan proposed or halted, or a step waiting on its operator or its own approval | `#/actions?tab=plans&plan=<id>&database=<db>` | operator |
| `autonomy_promotion` | An earned-autonomy promotion the trust ledger proposed | `#/trust?database=<db>&proposal=<id>` | admin |
| `fact` | A proposed fact | `#/facts?database=<db>&fact=<id>` | operator |
| `runbook_signature` | A runbook whose latest version is an unsigned draft | `#/advanced/runbooks?database=<db>&runbook=<id>` | admin |
| `agent_request` | An agent's unexpired pending capability request | `#/agents?agent=<id>&request=<id>&database=<db>` | operator |
| `policy_exception` | A policy proposal waiting for ratification, an agent's `propose_policy_change` among them | `#/agents?tab=policy&proposal=<id>&database=<db>` | admin |
| `policy_exception` | A policy-set exception in force on the database (id `exception-<database_id>`): moderate without an expiry, safe and due at its expiry otherwise | `#/settings?tab=policy-sets&database=<db>` | admin |
| `advice` | A sprawl census TTL proposal for an unadopted discovered member with no real activity in 30 days (fleetpol-03); read once for the whole fleet, observe-only members included, and kept to the databases the caller may read | `#/manage-databases?database=<db>` | operator |

The inbox only reads. Every decision still goes through the item's own route
and the executor, ledger or store behind it, with the same approvals,
verification and audit as before.

### `GET /api/v1/inbox`

Viewer and up. Query parameters, all optional:

- `database`: one monitored database. An unknown database, or one your grants
  do not cover, is `404 database not found`; a malformed name is `400`.
- `kinds`: a comma-separated list of the kinds above. An unknown kind is `400`
  and the message lists the known kinds.
- `limit`: the items returned, from 1 to 10000 (default 500). Anything else is
  `400` with the bound in the message. The counts always cover every item.

```json
{
  "items": [
    {"kind": "change_approval", "id": "42", "database": "orders",
     "title": "Approve create_index", "why": "seq scans on orders",
     "risk": "high", "created_at": "2026-11-16T09:12:00Z",
     "due_at": "2026-11-17T09:12:00Z",
     "href": "#/actions?tab=pending&queue=42&database=orders",
     "source": "sage.action_queue", "class": "create_index",
     "actionable": true}
  ],
  "counts_by_kind": {"change_approval": 1, "plan_approval": 0, "...": 0},
  "total": 1,
  "lower_bound": false,
  "truncated": false,
  "errors": []
}
```

Items are sorted by risk (`high`, then `moderate`, then `safe`; an unknown
risk counts as `moderate`), then oldest first. `actionable` says whether your
role on the item's database decides that kind: always `false` for a viewer,
and `false` on a database where a grant makes you a viewer. A change approval
names its action `class` (its action type); other kinds leave it out.

Each source is read per database with a 2 second timeout. A source that could
not be read is named in `errors` (`{source, database, error}`, for example
`timed out after 2s` or `not connected`) and the other sources still list;
`lower_bound` is then `true` and `total` counts what was read, so a badge shows
`N+`. The inbox never answers an empty list for a read that failed.

With `api.database_grants` on, a user scoped by grants sees and counts only the
databases they are granted.

### `GET /api/v1/inbox/count`

The same read and parameters, without the items:
`{"total", "counts_by_kind", "lower_bound", "errors"}`.

### `GET` and `POST /api/v1/inbox/seen`

The bare path reads or advances the signed-in person's fleet visit in
`sage.users.inbox_seen_at`. `GET` returns `{"seen_at":null}` on a first visit,
otherwise an RFC 3339 time. `POST` accepts `{"seen_at":"2026-11-16T09:00:00Z"}`
or an empty body for now. The time only moves forward and cannot exceed
server time. Every role can mark its own visits. Expect `400` for a bad body,
`401` without a signed-in user, and `404` without a control database or user row.

For a single database use [scoped Inbox visits](inbox-visits.md). Keep that
database's `scope_id` and server activity timestamp together. Never fall back to
the fleet path on a scoped error.

### The Inbox page

The Inbox at `#/` lists pending decisions. Open a change to review its evidence,
SQL, risk and recovery. A viewer can inspect the issue and hand it off. An
operator or administrator with access can decide. Each decision uses its own
route with `X-Sage-Surface: inbox`. Partial results identify the missing source.
The navigation badge uses `/api/v1/inbox/count`, with `N+` for a lower bound
and `99+` above 99.

The [activity feed](outcome-activity.md) covers the last 24 hours on a first
visit. A complete view advances the bookmark after five visible seconds.
Switching databases, hiding the tab or losing coverage cancels the countdown.
Marking a visit grants no approval. The Value summary is at `#/ledger?section=value`.

### Changes and recovery

`#/actions?tab=<key>` opens `plans`, `recommendations`, `pending`, `progress`,
`executed` or `decisions`, according to role. Use `queue=<id>` for a waiting
proposal, `plan=<id>` for a plan and `action=<id>` for an execution. Include
`database=<name>` to identify the intended database.

Before `POST /api/v1/actions/{id}/rollback`, read the execution and review its
rollback preview. The dashboard sends the current `rollback_review` in `If-Match`
and a reason of 3 to 500 characters. Reopen after an actor or database change.
See [Undo a change](reviewed-rollback.md) for the request and outcome checks.

### `POST /api/v1/approvals/{id}/approve` and `POST /api/v1/approvals/{id}/reject`

Read `GET /api/v1/approvals/{id}?database=orders`. Review the current card and
echo its opaque `card_hash` on the same database. Approval needs that fingerprint.
Rejection also needs a reason. Older reason-only callers lack protection against
changes before the request. The authenticated caller supplies the actor.
On a conflict, read the current request and decide again. See
[Review a database change](reviewed-approvals.md) for examples, scheduling,
legacy behavior and checks before retrying an uncertain request.

The approve route accepts `wait` once, in whole seconds from 1 to 25. By default
it waits up to 750 ms. A fast result or scheduled change returns HTTP 200.
Check `executed` and `verification_status` before reporting a verified change.
HTTP 202 means the server is still working. Keep the returned `id`, `queue_id`
and `database`. Follow progress with GET requests instead of posting again.

### `GET /api/v1/changes/{id}?database=orders`

Use the queue ID and database from the approval receipt. Check that both ID
fields and the database still match. A `pending`, `approved` or `executing`
change has no final result yet. A `scheduled` change awaits its window. Once
`executed` is true, use `action_log_id` to find the execution and check
`verification_status`. On failure, inspect `failure.code` and `failure.detail`
when available. For `indeterminate` or `executed_but_unrecorded`, check the
database and execution history before deciding whether to retry.

### `POST /api/v1/approvals/bulk-approve`

An admin or fleet-wide operator can submit 1 to 50 safe changes. Each item
needs its own queue ID, database and HTTP card hash. Check every result in
order against both identity fields. See [the bulk request and response
examples](reviewed-approvals.md#approve-several-safe-changes).

### `POST /api/v1/approvals/{id}/approve-and-allow`

Only a signed-in human administrator can grant unattended operation on a
database. An action approval can succeed even if promotion fails. Check both
results in the [promotion response](reviewed-approvals.md#approve-and-change-future-behavior).

### Approval list keys

On **Waiting on you** cards and in the Inbox, `j` and `k` move the selection,
`Enter` opens it, `r` opens the rejection reason and `s` opens snooze options.
Use `x` to mark a safe item and `a` to open the confirmation for the selected
card or marked items. Shortcuts pause in text fields and dialogs. `Enter` on
a focused control activates that control. Use `?` for the shortcut guide.

### Over MCP

`get_inbox` answers the same payload to an agent supervisor
([MCP](mcp.md#get_inbox)). It is read-only, takes only `database`, `kinds` and
`limit`, and every item it returns is `actionable: false`: an agent decides
nothing from the inbox.

### Decision latency

Decision requests may send `X-Sage-Surface: inbox|page|chat|api|cli` (absent or
unknown counts as `api`). The API access log records it as `decided_from`, and
`pg_sage_inbox_decision_seconds` records how long the item had waited, by kind
and surface. Today the action approve and reject, fact confirm and reject,
runbook sign, agent request deny and autonomy approve and reject routes feed
it, and each item a bulk approve approves or schedules.
`pg_sage_inbox_items` is the waiting count by kind at the last complete
fleet-wide inbox read ([Metrics](metrics.md)).

## Outcome ledger

The outcome ledger answers "what did pg_sage change, and what did it do": one
row per change pg_sage executed, with what it was, why, how it came to run,
the effect it expected, the effect the verifier measured, the verdict and
whether the change can still be rolled back. It reads `sage.action_log`,
lab-01's verdict record (`sage.action_outcome`), the decision, the approval
card and the plan step, and writes nothing. A failed action changed nothing
and is not a row. The dashboard shows it at `#/ledger`.

### `GET /api/v1/outcomes`

Use [activity mode](outcome-activity.md) to see late decisions and outstanding
regressions across visits. The default execution ledger below keeps the same
window, accounting and permissions.

Viewer and up. Query parameters, all optional:

- `since`: the window, a duration from `1s` to `9600h` (the 400-day history
  retention), such as `24h` (the default) or `168h`. Anything else is `400`
  with the range in the message. A change executed exactly `since` ago is in
  the window.
- `database`: one monitored database. An unknown database, or one your grants
  do not cover, is `404 database not found`; a malformed name is `400`.
- `verdict`: one of `pending`, `improved`, `no_change`, `regressed`,
  `inconclusive`, `unverifiable`, `expired`; anything else is `400`.
- `evidence`: only the changes a decision's or a credited incident's evidence
  id cites (at most 200 characters).
- `limit`: the rows returned, from 1 to 10000 (default 500). The summary
  covers every change in the window.

```json
{
  "since": "24h",
  "rows": [
    {"action_id": 12, "database": "orders", "action_type": "create_index",
     "what": "Add an index", "why": "orders lookups read 1.2 GB per call",
     "origin": "approved",
     "expected": {"metric": "blocks_per_call", "change_pct": -40, "source": "hypopg"},
     "measured": {"metric": "blocks_per_call", "change_pct": -42},
     "verdict": "improved", "rollback_state": "available",
     "evidence_id": "ev-orders-1", "finding_id": 9, "saved_hours": 0.75,
     "executed_at": "2026-11-16T03:00:00Z"}
  ],
  "summary": {"changes": 1, "verified": 1, "reverted": 0, "inconclusive": 0,
              "pending": 0, "measured": 1, "measured_share": 1},
  "truncated": false,
  "errors": []
}
```

- `origin` is `plan` (a step of an approved change plan), `approved` (a person
  approved it), `agent` (an agent ran it under its grant) or `autonomous`
  (pg_sage ran it under policy and trust).
- `expected` is the prediction stored before the change ran, else the plan
  step's expectation; `null` when there was none.
- `measured` is the verifier's measured change in percent, to one decimal
  place. It is `null` with `measured_reason` while the change is not judged
  yet, or where the verifier declares the target unverifiable (for example a
  scale-to-zero suspend broke the counters' epoch).
- `verdict` is `pending` until the verifier decides, then one of the verdicts
  above (lab-01's verdicts in the plan engine's words: `neutral` is
  `no_change`, `insufficient_evidence` is `inconclusive`).
- `rollback_state` is `available`, `rolled_back`, `rollback_failed`,
  `rolling_back` (a rollback still running) or `not_reversible` (no rollback
  statement).
- `summary.verified` counts changes judged on a measurement (improved, no
  change, regressed); `inconclusive` counts inconclusive, unverifiable and
  expired ones; `measured_share` is `measured / changes` to three places and
  `null` (not 0) for a window with no changes.
- `truncated` is `true` when the window held more than 10000 changes on a
  database: the summary then covers the newest 10000.
- A database that could not be read is named in `errors`
  (`{database, error}`, for example `read outcomes: orders: not connected`);
  its changes are missing, never shown as none. The details are in the
  sidecar's log.

With `api.database_grants` on, a user scoped by grants sees only the databases
they are granted.

### Over MCP and the CLI

`get_outcomes` answers the same payload to an agent ([MCP](mcp.md#get_outcomes));
`get_ledger` still reads policy decisions. `pg_sage ledger` prints one
database's ledger, one line per change, or this payload with `--json`:

```sh
pg_sage ledger --since 24h [--database NAME] [--verdict V] [--limit N] [--json] [--dsn DSN]
```

It reads the pg_sage tables of the database named by `--dsn`, else
`SAGE_HISTORY_MONITORED_DSN`, else `SAGE_META_DB` (like `pg_sage history`);
`--database` names it in the output (default: the DSN's database name). It
only reads, exits 0 for a read and 2 for a usage error or a database it could
not read (the error goes to stderr and nothing to stdout).

`pg_sage_outcomes_measured_ratio{database}` is the share of the last 24 hours'
changes with a measured effect at the last complete ledger read of that window
([Metrics](metrics.md)).

## Backfill pressure

### `GET /api/v1/databases/{db}/pressure`

Viewer, or a read-scope API token sent as `Authorization: Bearer` (operator or agent
token, as for [migration lint](migration-ci.md)); read scope on `{db}`, and a
token limited to other databases gets 404. Query parameters: `table` (the target table,
schema-qualified when it is not on the search path; resolved with `to_regclass`, never
interpolated), `job` (echoed back) and `batch` (the current batch size). A backfill calls
it between batches: `verdict` is `proceed`, `slow` or `stop`. `batch_factor` halves for
each input in its slow band and is 0 to stop; `suggested_batch` is `batch` times it;
`sleep_seconds` is the time for replica lag to fall under its slow limit at the measured
catch-up rate (at least the 2 s cache period). Each input carries its value, unit, limits,
band, freshness and, when it is unknown or not applicable, the reason. The limits are the
policy's [`pressure` block](policy-gate.md#backfill-pressure). Answers are cached for 2 s
per table, so a tight loop cannot load the server, and the check never acts. The MCP tool
`check_pressure` is the same check.

Errors: an unknown table (or a name that is not a valid one) is 404 `table_not_found`; a
bad `batch`, a control character or an over-long `table` or `job` is 400
`invalid_request`; a database that is not connected is 503 `pressure_unavailable`; inputs
that could not be read at all are 503 `pressure_unreadable` with `Retry-After: 2`. Treat
no answer as `stop`.

```json
{"database": "orders", "table": "public.events", "job": "backfill-42",
 "verdict": "slow", "batch_factor": 0.5, "suggested_batch": 500, "sleep_seconds": 3.1,
 "reasons": ["replica_lag_seconds 9.2 s is at or past its slow limit 7.5"],
 "inputs": [{"name": "replica_lag_seconds", "state": "known", "value": 9.2, "unit": "s",
   "slow_limit": 7.5, "stop_limit": 15, "band": "slow", "required": true,
   "observed_at": "2026-11-17T12:00:00Z", "age_seconds": 0.1},
  {"name": "free_storage_pct", "state": "unknown", "value": null, "unit": "%",
   "slow_limit": 30, "stop_limit": 20, "required": false,
   "reason": "no cloud storage adapter for this database (free storage is read from the provider's API)"}],
 "checked_at": "2026-11-17T12:00:00Z", "cached_until": "2026-11-17T12:00:02Z"}
```

## Backfill jobs

A backfill registers the `application_name` its sessions run under, so pg_sage can tie a
backend to the job; the CLI, a psql loop and a GitHub Actions step are in
[Backfill pressure](backfill-pressure.md).

### `POST /api/v1/databases/{db}/pressure-jobs`

Operator on `{db}`, or an operator's API token with the `propose` scope (an agent token is
refused). Body: `application_name` (required, 1-63 printable ASCII characters, not
containing `pg_sage`), `table` (optional, the table the job writes), `enforce` (default
false) and `ttl_seconds` (default 86400, at most 604800). Registering a name that already
has an active job in `{db}` refreshes that job. 201 with the job:

```json
{"id": 7, "database": "orders", "application_name": "backfill_orders",
 "table_name": "public.orders", "registered_by": "token:3f2a", "enforce": true,
 "created_at": "2026-11-17T12:00:00Z", "expires_at": "2026-11-17T18:00:00Z"}
```

With `enforce`, after two consecutive `stop` verdicts on the job's table while one of its
sessions is still writing, pg_sage queues `cancel_backend` for that session in the approval
queue (finding category `pressure_job`); it runs only when a person approves it, and only
if the job, the stop and the session are all still there. Errors: a bad body is 400
`invalid_request`; an unknown database (or one the token may not use) is 404; a database
that is not connected or a job store that cannot be written is 503.

### `GET /api/v1/databases/{db}/pressure-jobs`

Viewer, or a read-scope API token. `{"jobs": [...]}`, the active jobs of `{db}`.

### `POST /api/v1/databases/{db}/pressure-jobs/{id}/end`

Operator, or an operator token with the `propose` scope. Ends an active job now and
returns it; an unknown or already ended job is 404 `job_not_found`.

## Sage Review grade

### `GET /api/v1/databases/{db}/review/grade`

Viewer; read scope on `{db}`. The latest graded run of the database (`done` or `partial`),
the one before it and the delta between them (see [Sage Review](review.md)). Before the
first grade, `latest`, `previous` and `delta` are null; the first grade's delta is the
whole report (`first_run: true`). It never starts a grade. The MCP tool `review_grade` is
the same read. `why_now` is the triggers the latest run consumed or coalesced, oldest first,
each with its `kind`, `detail`, `fired_at`, `state`, `run_id` and `coalesced_into` (empty
for a grade and before the first run). A database that is not connected is 503
`database_unavailable`. An unmonitored database is 404. The example shows selected fields.

```json
{"latest": {"id": 12, "database": "orders", "kind": "grade", "triggers": ["daily"],
  "rubric_version": "pg_sage-rubric/1", "status": "done",
  "grade": {"overall": "B", "overall_score": 84.5, "coverage_pct": 77.1,
    "known_dimensions": 6, "dimensions": [{"dimension": "schema", "letter": "A",
      "score": 92.31, "coverage": 100, "checks": [{"check": "schema.duplicate_index",
        "status": "pass", "weight": 2, "evidence": ["first_look:40#duplicate_index"]}]}]}},
 "previous": {"id": 11, "database": "orders"},
 "delta": {"first_run": false, "rubric_changed": false, "from_overall": "B",
  "to_overall": "B", "dimensions": []},
 "why_now": []}
```

The Review page also reads `running` (the run in progress), `report` (the latest grade's
model status and ranked findings) and `viewed_at` (the caller's first opening of that grade).
A grade-only run has a skipped model pass. The optional `investigation` has its own
run ID and `why_now`. Its grade may precede the latest grade. An `investigation_error`
indicates unavailable status even when the grade request returned HTTP 200.

Above 9007199254740991, numeric IDs retain their original fields and gain exact decimal
strings. Prefer `latest_id_text` for `latest.id`, `previous_id_text` for `previous.id`,
`report.run_id_text` for `report.run_id` and `run_id_text` on the viewed receipt.
Compare exact strings before linking a report. Never construct a link from a rounded ID.

The HTTP response also includes `activation` for the selected database. `mode` is
`off`, `grade_only`, `report` or `approval`. The last mode can propose a plan for
human approval. It grants no execution rights. `state` is `disabled`, `stopped`,
`waiting_grade`, `ready`, `queued`, `running`, `reviewed` or `unavailable`.
`reviewed` means an investigation record exists. Use the record for its live state,
including a pause or an observation still collecting data.

`coverage` counts complete UTC hours toward automatic enrollment. A database with a
previous full review uses `calendar_at` instead. This is the next calendar trigger time.
`interval_hours` is the coalescing period after a trigger fires. For a queued review,
`not_before` gives the end of the normal window. An upgrade request can advance it.
The leader may pick up a due group later. An unavailable status preserves the grade.

`model_pass`, `model_runs`, `model_possible`, `hash_identifiers`, `clone_experiments`
and the episode limits describe active configuration. Provider availability, actual cost
and remaining quota are checked separately. `fleet_triage_possible` warns that a fleet
pass can use a provider independently of the database's review model setting.

### `POST /api/v1/databases/{db}/review/first`

Only a signed-in administrator can request a first investigation. Send an empty body
or `{}` with no query parameters. Check `activation.can_request` first. The database
must have a completed or partial grade, with Deep Review active. This is an explicit
early enrollment and can yield a request for more measurements when history is thin.

HTTP 202 with `{"state":"queued","created":true}` records the request. `created:false`
means a queued or claimed review already covers the database. Both use the normal
leader, coalescing interval and budgets. The route never starts a model call, changes
settings or approves work. A scheduled investigation may use a configured model.
The leader rechecks the emergency stop before starting a requested investigation.
If the database is stopped, the request stays queued until it is resumed.
Refresh the grade to follow its progress. HTTP 409 means the member is ineligible
or an investigation already exists. HTTP 503 means the queue, database or readiness
could not be confirmed. Check the grade before retrying.

### `GET /api/v1/databases/{db}/review/runs/{id}`

A viewer with access to the database can read one retained investigation, including
its stages, observation, linked plan and outcome where available. Use the positive
decimal run ID. Prefer `run_id_text` in JavaScript. The read leaves the grade's
viewed receipt and the investigation state unchanged. Malformed IDs return 400,
missing investigations return 404 and unavailable investigation reads return 503.

`handoff` describes the next safe step for this investigation. Match `database` and
the decimal string `run_id` to the requested record. For example, when review 8 on
`orders` is paused, `owner` is `admin`, `task` is `review` and `change` is `held`.
`heading` and `detail` explain how to proceed. Without a reliable comparison,
`missing` explains the evidence gap. Comparing adjacent hours requires two completed
UTC hours with at least ten calls each and no reset. A handoff grants no authority to act.

Use positive decimal integers through 9223372036854775807 without signs or leading zeros
for run paths, including viewed receipts and controls, and for gate approvals.

An admin with database access can send a POST under
`/api/v1/databases/{db}/review/runs/{id}/` with one of these suffixes.

| Suffix | Effect |
|---|---|
| `pause` | Put active work on hold without renewing its budget or deadline |
| `resume` | Queue held work or request a fresh observation check |
| `cancel` | Stop investigation reads and close the observation subscription |

Success returns the `run_id` and the accepted operation in `accepted`. Refresh after
a 409 transition conflict. None of these operations approves a plan, supplies
measurements or reverses a dispatched action. See [Deep Review](deep-review.md).

### `POST /api/v1/databases/{db}/review/runs/{id}/viewed`

Any signed-in role, scoped like a read of `{db}`; no body. Records the caller's first opening
of a finished review (`done` or `partial`) in `sage.review_view`, once per run and user, and
answers `{"run_id": 12, "viewed_at": "2026-11-16T10:00:00Z", "first": true}`; a repeat
answers the same time with `first: false`. It decides nothing and changes no monitored data.
An id that is not a positive integer is 400, a request without a user id 401, an unknown
database or run 404, a running or failed run 409, a disconnected database 503.

## Sage Review scorecard

### `GET /api/v1/databases/{db}/review/scorecard`

Viewer; read scope on `{db}`. The database's review scorecard since `since` (RFC 3339; default
the last 90 days), the newest G-M1 and G-M2 evaluations of the model gate (`gate`, empty
before the first) and the thresholds (see
[the model gate](review.md#scorecard-and-the-model-gate)). `by_origin` and `by_generator` hold
the counts; `per_review` is each review, newest first. A bad `since` is 400. The MCP tool
`review_scorecard` is the same read.

`reviews` counts the returned `per_review` rows. Each row's `run.database` must
match `scorecard.database`. Use `run.id_text` for IDs above 9007199254740991.
Gate evaluations may cover a different time window. A qualified G-M1 row identifies
the database and actions in `scope`. Check each row's `model` against `evidence.model`.
A top-level `pending_unavailable` of `true` means the pending G-M1 evaluation can no
longer be approved, for example after it expires. Check the Inbox for current work.
Approval always rechecks the evidence, even when this flag is absent.

For example, before any review or evaluation, the scorecard is empty.

```json
{"scorecard": {"database": "orders", "since": "2026-10-01T00:00:00Z", "reviews": 0,
  "by_origin": {}, "by_generator": {}, "model_only_accepted": 0, "per_review": []},
 "gate": [],
 "thresholds": {"min_reviews": 50, "max_gap_points": 10, "max_revert_pct": 2}}
```

### `POST /api/v1/databases/{db}/review/gate/{id}/approve`

An admin can approve the newest pending G-M1 evaluation for the database. Approval
covers only the model and actions qualified by that decision. A stale or decided
evaluation returns 409, an unknown ID 404 and a malformed ID 400. At execution the
latest evaluation must match the grant and be less than an hour old. Deep Review
investigations are excluded from qualification. The pilot still needs a human plan
decision. See [the model gate](review.md#scorecard-and-the-model-gate).

## The cases response in a fleet

`GET /api/v1/cases` reads every database concurrently (at most 8 at a
time), each under its own 5-second deadline. One database that is down or
slow does not hide the others:

- `unavailable` lists each database whose cases could not be read, as
  `{"database": "pg2", "error_class": "connection"}`. `error_class` is
  `timeout`, `connection` or `query`; the raw error stays in the sidecar
  log (`cases read failed for database`). A fleet request (`database=all`
  or no parameter) still answers `200` with the other databases' cases. A
  request for one database that cannot be read answers `503` with
  `error_class`. A database that could not connect when the sidecar
  started is listed as `connection` too (log line `cases read skipped
  for database without a pool`).
- `truncated` names each database whose list was cut at its cap, per
  source: `{"pg1": {"findings": true, "incidents": false, "query_hints":
  false}}`. The caps are 500 open findings (most severe first), 100 open
  incidents and 200 query hints per database.
- `?case=<case id>` also loads that one case from its database when the
  capped list does not carry it; `focus` reports `{"case", "found",
  "loaded"}`. The Cases page uses this for case links.
- A case whose action history could not be read carries
  `"actions_unavailable": true`, so an empty `actions` list does not read
  as "nothing was done".
- `?limit=N` (1 to 100) returns the top N cases of the global rank
  (severity, then time to impact, then most recent); `total` still counts
  every case and `limit` echoes N. `?summary=1` returns each case without
  `evidence`, `action_candidates`, `actions`, `recommendation`,
  `recurrence`, `why` and `source_ids`, adding `has_action_candidates`,
  and sets `"summary": true`. Neither combines with `?case=` (`400`). The
  Overview's **Top Cases** tab uses `?summary=1&limit=5`, names each
  `unavailable` database, and links each row to its case.
- `?finding_source=<subsystem>` keeps only that subsystem's open findings
  (for example `optimizer`, `rules` for the analyzer, or `forecaster`). The
  filter runs in the database read, before the 500-finding cap, so a
  low-severity optimizer finding is not lost behind other findings.
  Incidents and query hints are left out and the response says
  `"filtered": {"finding_source": "optimizer"}`. Every response lists the
  accepted values in `finding_sources`. An empty value means no filter; any
  other value answers `400` with `"code": "unknown_finding_source"`. The
  Cases page's **Finding source** select uses it and keeps the choice in
  the URL (`#/cases?finding_source=optimizer`).

All of these fields are additive; existing fields are unchanged.
`GET /api/v1/shadow-decisions` serves each database's shadow ledger (see
[Shadow mode](configuration.md#shadow-mode)).

Fleet routes (sample responses in [Fleet Mode](fleet.md#api-routes)). With
two databases, pass `min_databases=2`: a fleet finding needs 3 databases by
default.

```bash
curl -b cookies.txt 'http://localhost:8080/api/v1/fleet/findings?min_databases=2'
curl -b cookies.txt 'http://localhost:8080/api/v1/fleet/lookalikes?database=production'
curl -b cookies.txt http://localhost:8080/api/v1/fleet/leader
```

The leader route names the control database the lease lives in
(`control_datname`, and `control_system_identifier` where the provider allows
`pg_control_system()`), and `leadership_refused` with its reason when this
sidecar refused to lead. A second sidecar for this fleet must use the same
`--meta-db`; a YAML fleet without a meta database needs
`fleet_learning.control_database` pinned on every sidecar instead (see
[Leader election](fleet.md#leader-election)).

Metrics:

```bash
curl -s http://localhost:8187/metrics | head
```

## Route reference

<!-- BEGIN API ROUTES -->

A route appears when its feature and storage are available. The same route can have different access requirements across deployment modes.

For JSON errors, branch on `code`. Show `error` and `fix`, and retain `ref` for support. Common responses include `session_ended` (401), `not_allowed` (403), `not_found` (404), `wrong_method` (405) and `too_many_requests` (429). Honor `Retry-After` on 429 and 503. A failed write may need fresh review before retrying.

The access column gives the minimum route gate. Self-authenticating routes check their own credentials. The database column describes the source of the database name or the restriction. Aggregates include only visible databases. Fleet-only routes require access across the fleet. A dash means no extra scope declared at this gate.

| Method and path | Access | Database | Purpose |
|---|---|---|---|
| `/` | public | — | Open the application |
| `/api/v1/specialist/` | self-auth | — | Serve the Postgres specialist protocol |
| `/health` | public | — | Check that the process responds |
| `/ready` | public | — | Check whether startup and control storage are ready |
| `DELETE /api/v1/agents/{id}/identities` | admin | — | Unlink an external identity from an agent |
| `DELETE /api/v1/auth/sessions` | viewer-write | — | Sign out this account's other sessions |
| `DELETE /api/v1/chatops/identities/{id}` | admin | — | Unlink a chat account |
| `DELETE /api/v1/config/databases/{id}/{key}` | admin | — | Remove one database override |
| `DELETE /api/v1/config/global/{key}` | admin | — | Restore a shared setting to its source value |
| `DELETE /api/v1/databases/managed/{id}` | admin | — | Stop managing a registered database |
| `DELETE /api/v1/databases/{db}/answers/{id}` | operator | database:path:db | Allow pg_sage to ask a deferred question again |
| `DELETE /api/v1/mcp/tokens/{id}` | admin | — | Revoke one MCP key |
| `DELETE /api/v1/notifications/channels/{id}` | admin | — | Remove a message destination |
| `DELETE /api/v1/notifications/mutes` | admin | — | Remove a notification mute |
| `DELETE /api/v1/notifications/rules/{id}` | admin | — | Remove a delivery rule |
| `DELETE /api/v1/restart` | admin | — | Cancel a restart waiting for changes to finish |
| `DELETE /api/v1/users/{id}/database-grants/{database}` | admin | — | Remove access granted on one database |
| `DELETE /api/v1/users/{id}/oidc` | admin | — | Unlink the user's sign-in provider |
| `DELETE /api/v1/users/{id}` | admin | — | Delete a user |
| `GET /api/v1/action-outcomes` | viewer | aggregate | List recorded action outcomes |
| `GET /api/v1/actions/pending/count` | operator | aggregate | Count changes awaiting review |
| `GET /api/v1/actions/pending/count` | operator | fleet-only | Count changes awaiting review |
| `GET /api/v1/actions/pending` | operator | aggregate | List changes awaiting review |
| `GET /api/v1/actions/pending` | operator | fleet-only | List changes awaiting review |
| `GET /api/v1/actions/{id}` | viewer | aggregate | Inspect one proposed or completed change |
| `GET /api/v1/actions` | viewer | aggregate | List proposed and completed changes |
| `GET /api/v1/admission/{name}` | viewer | aggregate | Inspect the named admission control |
| `GET /api/v1/admission` | viewer | aggregate | List admission controls for database work |
| `GET /api/v1/agent-classifications/{database}/column` | viewer | database:path:database | Read an individual column classification |
| `GET /api/v1/agent-classifications/{database}` | viewer | database:path:database | List column classifications for a database |
| `GET /api/v1/agent-environments/{database}` | operator | database:path:database | Read the environment used for agent policy |
| `GET /api/v1/agentdb/decommission` | admin | admin-only | Inspect retirement status for the legacy agent database feature |
| `GET /api/v1/agents/freezes` | operator | fleet-only | Review active agent freezes |
| `GET /api/v1/agents/{id}/activity` | operator | fleet-only | Inspect an agent's recent activity |
| `GET /api/v1/agents/{id}/changes` | operator | fleet-only | List changes attributed to an agent |
| `GET /api/v1/agents/{id}/connection` | operator | fleet-only | Check whether an agent key has been used |
| `GET /api/v1/agents/{id}/grant-requests` | operator | fleet-only | List access requests made by the agent |
| `GET /api/v1/agents/{id}/grants` | operator | fleet-only | Review access granted to the agent |
| `GET /api/v1/agents/{id}/identities` | admin | admin-only | List identities bound to an agent |
| `GET /api/v1/agents/{id}` | operator | fleet-only | Read one agent and its current limits |
| `GET /api/v1/agents` | operator | fleet-only | List registered agents |
| `GET /api/v1/ai/example` | admin | admin-only | Preview an example of information sent to AI |
| `GET /api/v1/ai/providers` | admin | admin-only | List available AI service choices |
| `GET /api/v1/ai/sent` | admin | admin-only | Review information sent to AI |
| `GET /api/v1/ai/status` | viewer | fleet-only | Read the AI connection and budget status |
| `GET /api/v1/alert-log` | viewer | aggregate | List alert history |
| `GET /api/v1/approvals/{id}` | operator | aggregate | Open a decision and its current review evidence |
| `GET /api/v1/approvals` | operator | aggregate | List decisions awaiting approval |
| `GET /api/v1/audit/evidence/key` | admin | admin-only | Read the public evidence verification key |
| `GET /api/v1/audit/evidence` | admin | admin-only | Download audit evidence |
| `GET /api/v1/audit/siem` | admin | admin-only | Inspect external audit delivery |
| `GET /api/v1/audit/status` | admin | admin-only | Inspect audit collection and retention |
| `GET /api/v1/audit/verify` | admin | admin-only | Verify the recorded chain for a database |
| `GET /api/v1/auth/me` | viewer | global | Read the signed-in user's account |
| `GET /api/v1/auth/mode` | public | — | Identify the active sign-in method |
| `GET /api/v1/auth/oauth/authorize` | public | — | Begin sign-in through the configured provider |
| `GET /api/v1/auth/oauth/callback` | public | — | Finish the provider sign-in flow |
| `GET /api/v1/auth/oauth/config` | public | — | Read available sign-in provider options |
| `GET /api/v1/auth/sso` | viewer | global | Check linked sign-in status |
| `GET /api/v1/briefings/latest` | viewer | aggregate | Open the latest briefing |
| `GET /api/v1/briefings` | viewer | aggregate | List saved briefings |
| `GET /api/v1/case-tickets` | viewer | fleet-only | List handoff tickets |
| `GET /api/v1/cases` | viewer | aggregate | List issues with their investigation history |
| `GET /api/v1/changes/{id}` | operator | aggregate | Read the execution and verification status of a reviewed change |
| `GET /api/v1/chatops/identities` | admin | admin-only | List linked chat identities |
| `GET /api/v1/cloud-telemetry` | viewer | aggregate | Read cloud metrics used by pg_sage |
| `GET /api/v1/config/audit` | admin | admin-only | See who changed settings and when |
| `GET /api/v1/config/databases/{id}` | admin | admin-only | Read the database's effective settings |
| `GET /api/v1/config/global` | admin | admin-only | Read shared settings and their generations |
| `GET /api/v1/config/yaml` | admin | admin-only | Export settings with secret placeholders |
| `GET /api/v1/config` | viewer | fleet-only | Inspect the effective configuration |
| `GET /api/v1/databases/managed/{id}` | admin | admin-only | Read one database registration |
| `GET /api/v1/databases/managed` | admin | admin-only | List saved database registrations |
| `GET /api/v1/databases/{db}/answers` | operator | database:path:db | List decisions deferred or declined for this database |
| `GET /api/v1/databases/{db}/ask/budget` | viewer | database:path:db | Read the remaining budget for questions |
| `GET /api/v1/databases/{db}/ask/conversations/{id}` | viewer | database:path:db | Open a conversation |
| `GET /api/v1/databases/{db}/ask/conversations` | viewer | database:path:db | List conversations about this database |
| `GET /api/v1/databases/{db}/ask/questions` | viewer | database:path:db | List suggested database questions |
| `GET /api/v1/databases/{db}/ask/runs/{id}` | viewer | database:path:db | Read progress on a question |
| `GET /api/v1/databases/{db}/backup` | viewer | database:path:db | Review backup responsibility and available evidence |
| `GET /api/v1/databases/{db}/checkup` | viewer | database:path:db | Read the latest database checkup |
| `GET /api/v1/databases/{db}/facts/peak-suggestion` | viewer | database:path:db | Inspect the suggested busy period |
| `GET /api/v1/databases/{db}/investigations/{id}/events` | viewer | database:path:db | Follow investigation events |
| `GET /api/v1/databases/{db}/investigations/{id}/evidence/{evidence}` | viewer | database:path:db | Read one item of investigation evidence |
| `GET /api/v1/databases/{db}/investigations/{id}/export` | operator | database:path:db | Export an investigation |
| `GET /api/v1/databases/{db}/investigations/{id}/maintenance` | viewer | database:path:db | Review investigation maintenance proposals |
| `GET /api/v1/databases/{db}/investigations/{id}/proposals` | viewer | database:path:db | List actions proposed by an investigation |
| `GET /api/v1/databases/{db}/investigations/{id}/replay-case` | operator | database:path:db | Get the investigation as a replay case |
| `GET /api/v1/databases/{db}/investigations/{id}/similar` | viewer | database:path:db | Find similar investigations |
| `GET /api/v1/databases/{db}/investigations/{id}/transcript` | viewer | database:path:db | Read the investigation transcript |
| `GET /api/v1/databases/{db}/investigations/{id}` | viewer | database:path:db | Read an investigation |
| `GET /api/v1/databases/{db}/investigations` | viewer | database:path:db | List investigations on this database |
| `GET /api/v1/databases/{db}/permission` | viewer | database:path:db | Read what pg_sage may do on this database |
| `GET /api/v1/databases/{db}/pressure-jobs` | viewer | database:path:db | List jobs consuming the database's work budget |
| `GET /api/v1/databases/{db}/pressure` | viewer | database:path:db | Inspect load and whether more work can run |
| `GET /api/v1/databases/{db}/restore-drills` | viewer | database:path:db | Review restore drill history |
| `GET /api/v1/databases/{db}/review/grade` | viewer | database:path:db | Get the latest database review grade |
| `GET /api/v1/databases/{db}/review/runs/{id}` | viewer | database:path:db | Read one review run |
| `GET /api/v1/databases/{db}/review/scorecard` | viewer | database:path:db | Read the review scorecard |
| `GET /api/v1/databases/{db}/runbooks/{id}/runs` | viewer | database:path:db | List executions of a runbook |
| `GET /api/v1/databases/{db}/runbooks/{id}` | viewer | database:path:db | Read the selected runbook |
| `GET /api/v1/databases/{db}/runbooks` | viewer | database:path:db | List saved runbooks |
| `GET /api/v1/databases/{db}/upgrade-brief/history` | viewer | database:path:db | List or open saved upgrade checklists |
| `GET /api/v1/databases/{db}/upgrade-brief` | viewer | database:path:db | Plan an upgrade from recorded database evidence |
| `GET /api/v1/databases/{db}/workload-packs/{sha}/evidence/{id...}` | viewer | database:path:db | Read evidence attached to a workload pack |
| `GET /api/v1/databases/{db}/workload-packs/{sha}/export` | admin | admin-only | Export a workload pack |
| `GET /api/v1/databases/{db}/workload-packs/{sha}` | viewer | database:path:db | Open a specific workload pack |
| `GET /api/v1/databases/{db}/workload-packs` | viewer | database:path:db | List captured workload packs |
| `GET /api/v1/databases` | viewer | aggregate | List databases visible to this account |
| `GET /api/v1/debug/pprof/{$}` | admin | admin-only | List available runtime profiles |
| `GET /api/v1/debug/pprof/{name}` | admin | admin-only | Read a named runtime profile |
| `GET /api/v1/decisions` | operator | aggregate | Review recorded decisions |
| `GET /api/v1/deployment/status` | admin | admin-only | Inspect deployment and service status |
| `GET /api/v1/derived-settings` | viewer | aggregate | Inspect settings suggested from measurements |
| `GET /api/v1/doctor` | admin | admin-only | Check a connection and explain missing access |
| `GET /api/v1/events` | viewer | aggregate | Subscribe to live application events |
| `GET /api/v1/facts/coverage` | viewer | aggregate | Inspect which facts have evidence |
| `GET /api/v1/facts/match` | viewer | aggregate | Find matching facts |
| `GET /api/v1/facts` | viewer | aggregate | List database facts |
| `GET /api/v1/findings/categories` | viewer | global | List checks and whether each can report |
| `GET /api/v1/findings/stats` | viewer | aggregate | Count findings by category |
| `GET /api/v1/findings/{id}/pending-actions` | operator | fleet-only | List pending changes related to a finding |
| `GET /api/v1/findings/{id}/source-fix` | viewer | aggregate | Read a source-level correction for the finding |
| `GET /api/v1/findings/{id}` | viewer | aggregate | Read one finding |
| `GET /api/v1/findings` | viewer | aggregate | List detected database problems |
| `GET /api/v1/first-look` | viewer | fleet-only | Read the first database catalog scan |
| `GET /api/v1/fleet/findings` | viewer | aggregate | List findings across visible databases |
| `GET /api/v1/fleet/health` | viewer | aggregate | Read fleet health |
| `GET /api/v1/fleet/leader` | viewer | fleet-only | Identify the active fleet leader |
| `GET /api/v1/fleet/lookalikes` | viewer | fleet-only | Find similar databases |
| `GET /api/v1/fleet/readiness` | viewer | aggregate | Inspect which databases are ready |
| `GET /api/v1/fleet/recoverability` | viewer | aggregate | Review recovery coverage across databases |
| `GET /api/v1/forecasts/growth` | viewer | aggregate | Inspect forecast growth |
| `GET /api/v1/forecasts` | viewer | aggregate | Read capacity forecasts |
| `GET /api/v1/gitops` | admin | admin-only | Check configuration ownership and drift |
| `GET /api/v1/home` | viewer | aggregate | Rank visible databases by urgency |
| `GET /api/v1/inbox/count` | viewer | aggregate | Count pending Inbox items |
| `GET /api/v1/inbox/seen` | viewer | global | Read the user's last Inbox visit |
| `GET /api/v1/inbox` | viewer | aggregate | List work waiting in the Inbox |
| `GET /api/v1/incidents/active` | viewer | aggregate | List incidents still open |
| `GET /api/v1/incidents/{id}` | viewer | aggregate | Read one incident |
| `GET /api/v1/incidents` | viewer | aggregate | List recorded incidents |
| `GET /api/v1/investigations` | viewer | aggregate | Search investigations across databases |
| `GET /api/v1/issue` | viewer | database:query | Open one issue with its evidence |
| `GET /api/v1/issues` | viewer | aggregate | List urgent work with filters and paging |
| `GET /api/v1/lakebase-observability/history` | admin | admin-only | Read Lakebase monitoring history |
| `GET /api/v1/lakebase-observability/status` | viewer | fleet-only | Read Lakebase telemetry status |
| `GET /api/v1/llm/models` | viewer | global | List available models or report no configured provider |
| `GET /api/v1/llm/status` | viewer | fleet-only | Inspect model availability |
| `GET /api/v1/llm/usage` | viewer | fleet-only | Review current and historical model usage |
| `GET /api/v1/managed-changes` | viewer | aggregate | List changes to managed services |
| `GET /api/v1/mcp/oauth/issuers` | admin | admin-only | List supported MCP identity issuers |
| `GET /api/v1/mcp/tokens` | admin | admin-only | List issued MCP keys without their secrets |
| `GET /api/v1/metrics` | viewer | aggregate | Read metrics in JSON |
| `GET /api/v1/model-lift` | viewer | fleet-only | Compare model-assisted outcomes |
| `GET /api/v1/notifications/channels` | admin | admin-only | List saved notification destinations |
| `GET /api/v1/notifications/log` | operator | fleet-only | Read recent delivery results |
| `GET /api/v1/notifications/mutes` | admin | admin-only | List active notification mutes |
| `GET /api/v1/notifications/rules` | admin | admin-only | List routing rules |
| `GET /api/v1/notifications/weekly-line` | operator | fleet-only | Preview the weekly message |
| `GET /api/v1/onboarding/trust` | viewer | fleet-only | Inspect access required for each permission level |
| `GET /api/v1/onboarding` | viewer | fleet-only | Review connection and onboarding progress |
| `GET /api/v1/outcomes` | viewer | aggregate | Compare completed work with measured results |
| `GET /api/v1/plans/{id}` | viewer | aggregate | Open a plan and its ordered steps |
| `GET /api/v1/plans` | viewer | aggregate | List change plans |
| `GET /api/v1/policy-exceptions` | viewer | fleet-only | List exceptions to policy |
| `GET /api/v1/policy-sets/{name}/export` | viewer | fleet-only | Export one policy set |
| `GET /api/v1/policy-sets/{name}/members` | viewer | fleet-only | List databases matched by a policy set |
| `GET /api/v1/policy-sets` | viewer | fleet-only | List named policy sets |
| `GET /api/v1/policy/explain` | operator | aggregate | Explain how policy applies to a proposed change |
| `GET /api/v1/policy/history` | viewer | fleet-only | Inspect changes in policy over time |
| `GET /api/v1/policy` | viewer | fleet-only | Read the active execution policy |
| `GET /api/v1/provider-advice` | viewer | aggregate | Read provider-specific guidance |
| `GET /api/v1/queries/coverage` | viewer | aggregate | Inspect query collection coverage |
| `GET /api/v1/queries/top` | viewer | aggregate | Rank observed queries by cost |
| `GET /api/v1/queries/{queryid}/call-site` | viewer | aggregate | Find where a query originates |
| `GET /api/v1/queries/{queryid}` | viewer | aggregate | Read one query's observed performance |
| `GET /api/v1/query-hints` | viewer | aggregate | Read suggested query changes |
| `GET /api/v1/reachability` | public | — | Check whether the control database is reachable |
| `GET /api/v1/recommendations/{id}` | viewer | aggregate | Inspect a recommendation |
| `GET /api/v1/recommendations` | viewer | aggregate | List database recommendations |
| `GET /api/v1/restart` | admin | admin-only | Show changes delaying a restart |
| `GET /api/v1/self-cost` | viewer | aggregate | Measure the monitoring overhead of pg_sage |
| `GET /api/v1/settings/plain` | viewer | aggregate | Read everyday settings and their current values |
| `GET /api/v1/setup` | viewer | fleet-only | Resume setup at the first unfinished decision |
| `GET /api/v1/shadow-decisions` | viewer | aggregate | Review what pg_sage would have done |
| `GET /api/v1/snapshots/history` | viewer | aggregate | Read historical database samples |
| `GET /api/v1/snapshots/latest` | viewer | aggregate | Read the latest database sample |
| `GET /api/v1/specialist-requests` | operator | fleet-only | List requests from external coding agents |
| `GET /api/v1/sre/autonomy/bench-runs` | viewer | fleet-only | List incident benchmark runs |
| `GET /api/v1/sre/autonomy/game-days` | viewer | fleet-only | Inspect incident practice exercises |
| `GET /api/v1/sre/autonomy/history` | viewer | fleet-only | Read incident automation history |
| `GET /api/v1/sre/autonomy/proposals` | viewer | fleet-only | List proposals for incident automation |
| `GET /api/v1/sre/autonomy/rollouts/{id}` | viewer | fleet-only | Read one automation rollout |
| `GET /api/v1/sre/autonomy/rollouts` | viewer | fleet-only | List changes rolling out to incident automation |
| `GET /api/v1/sre/autonomy` | viewer | fleet-only | Read incident automation status |
| `GET /api/v1/sre/changes` | viewer | aggregate | Review recent system changes |
| `GET /api/v1/sre/slos/{name}` | viewer | aggregate | Read one service objective |
| `GET /api/v1/sre/slos` | viewer | aggregate | List service objectives |
| `GET /api/v1/trust` | viewer | fleet-only | Review current trust and safety limits |
| `GET /api/v1/tuning/calibration` | viewer | aggregate | Read calibration data for tuning |
| `GET /api/v1/upgrade-readiness` | viewer | fleet-only | Inspect risks before a PostgreSQL upgrade |
| `GET /api/v1/users/{id}/database-grants` | admin | admin-only | List a user's database grants |
| `GET /api/v1/users` | admin | admin-only | List application users |
| `GET /api/v1/value` | viewer | aggregate | Read evidence of work performed and its impact |
| `GET /api/v1/wait-load` | viewer | aggregate | Break down database load by wait type |
| `GET /api/v1/whynot` | operator | aggregate | Explain why a change could not run |
| `PATCH /api/v1/agents/{id}` | admin | — | Change an agent registration |
| `POST /api/v1/actions/execute` | operator | database:body | Submit an approved change for execution |
| `POST /api/v1/actions/{id}/approve` | operator | database:query | Approve a reviewed change |
| `POST /api/v1/actions/{id}/reject` | operator | database:query | Decline a reviewed change |
| `POST /api/v1/actions/{id}/rollback` | operator | database:query | Request reversal after reviewing the current state |
| `POST /api/v1/actions/{id}/schedule` | operator | database:query | Schedule a change |
| `POST /api/v1/actions/{id}/unschedule` | operator | database:query | Remove a pending schedule |
| `POST /api/v1/agent-classifications/{database}/scan` | operator | database:path:database | Scan columns for classification |
| `POST /api/v1/agent-classifications/{database}/{id}/confirm` | operator | database:path:database | Confirm a suggested column classification |
| `POST /api/v1/agent-classifications/{database}/{id}/reject` | operator | database:path:database | Reject a suggested column classification |
| `POST /api/v1/agentdb/decommission/ack` | admin | — | Acknowledge legacy agent data retirement |
| `POST /api/v1/agentdb/decommission/drop-legacy-tables` | admin | — | Remove retired agent database tables |
| `POST /api/v1/agents/connect` | admin | — | Create a scoped agent and its initial key |
| `POST /api/v1/agents/kill/release` | admin | — | Review or release an agent stop |
| `POST /api/v1/agents/kill` | admin | — | Contain an agent and report any unconfirmed sessions |
| `POST /api/v1/agents/{id}/changes/{cid}/confirm` | admin | — | Confirm a change attributed to an agent |
| `POST /api/v1/agents/{id}/freeze` | operator | fleet-wide | Pause an agent's access |
| `POST /api/v1/agents/{id}/grant-requests/{request}/approve` | operator | database:body | Approve the agent's requested access |
| `POST /api/v1/agents/{id}/grant-requests/{request}/deny` | operator | database:body | Deny the agent's requested access |
| `POST /api/v1/agents/{id}/grants/{grant}/revoke` | operator | database:body | Revoke a specific grant |
| `POST /api/v1/agents/{id}/grants` | operator | database:body | Grant an agent additional access |
| `POST /api/v1/agents/{id}/identities` | admin | — | Link an external identity to the agent |
| `POST /api/v1/agents/{id}/role` | admin | — | Prepare a database role for the agent |
| `POST /api/v1/agents/{id}/tokens` | admin | — | Issue an MCP key for the agent |
| `POST /api/v1/agents/{id}/unfreeze` | admin | — | Restore a frozen agent's access |
| `POST /api/v1/agents` | admin | — | Register an agent |
| `POST /api/v1/ai/connect` | admin | — | Save a tested AI connection |
| `POST /api/v1/ai/disconnect` | admin | — | Disconnect the AI service |
| `POST /api/v1/ai/models` | admin | — | Discover models at the proposed service |
| `POST /api/v1/ai/test` | admin | — | Test a proposed AI connection |
| `POST /api/v1/approvals/bulk-approve` | operator | fleet-wide | Approve a reviewed group of decisions |
| `POST /api/v1/approvals/{id}/approve-and-allow` | admin | — | Approve this decision and authorize matching work |
| `POST /api/v1/approvals/{id}/approve` | operator | database:query-or-only | Approve the reviewed decision |
| `POST /api/v1/approvals/{id}/reject` | operator | database:query-or-only | Decline or defer the question |
| `POST /api/v1/approvals/{id}/snooze` | operator | database:query-or-only | Pause a decision for a limited time |
| `POST /api/v1/audit/siem/{sink}/reanchor` | admin | — | Reset a delivery anchor after checking the external sink |
| `POST /api/v1/auth/break-glass` | self-auth | — | Sign in through the emergency access procedure |
| `POST /api/v1/auth/login` | public | — | Sign in and create a session |
| `POST /api/v1/auth/logout` | viewer-write | — | End the current session |
| `POST /api/v1/auth/oauth/link-grant` | self-auth | — | Create a short-lived sign-in linking grant |
| `POST /api/v1/case-tickets` | operator | database:body | Create a handoff ticket |
| `POST /api/v1/chatops/identities` | admin | — | Link a chat identity to an account |
| `POST /api/v1/chatops/slack/{channel}` | self-auth | — | Receive a signed Slack interaction |
| `POST /api/v1/chatops/telegram/{channel}` | self-auth | — | Receive a Telegram interaction |
| `POST /api/v1/config/validate-window` | admin | — | Validate a proposed maintenance window |
| `POST /api/v1/databases/managed/import` | admin | — | Import database registrations |
| `POST /api/v1/databases/managed/test-connection` | admin | — | Test a connection before saving |
| `POST /api/v1/databases/managed/{id}/test` | admin | — | Test a saved connection |
| `POST /api/v1/databases/managed` | admin | — | Register a database for monitoring |
| `POST /api/v1/databases/{db}/ask/runs/{id}/cancel` | viewer-write | — | Stop the selected question |
| `POST /api/v1/databases/{db}/ask/runs` | viewer-write | — | Start a question in the background |
| `POST /api/v1/databases/{db}/ask` | viewer-write | — | Ask a database question |
| `POST /api/v1/databases/{db}/checkup/run` | operator | database:path:db | Start a database checkup |
| `POST /api/v1/databases/{db}/copies/retire` | admin | — | Record that a missing copy was deliberately retired |
| `POST /api/v1/databases/{db}/investigations/{id}/maintenance/{pid}/request` | operator | database:path:db | Request approval for investigation maintenance |
| `POST /api/v1/databases/{db}/investigations/{id}/maintenance/{pid}/rollback` | admin | — | Request reversal of investigation maintenance |
| `POST /api/v1/databases/{db}/investigations/{id}/maintenance` | operator | database:path:db | Propose maintenance for the investigation |
| `POST /api/v1/databases/{db}/investigations/{id}/outcome` | operator | database:path:db | Record the outcome of an investigation |
| `POST /api/v1/databases/{db}/investigations/{id}/pin` | operator | database:path:db | Pin an investigation |
| `POST /api/v1/databases/{db}/investigations/{id}/proposals/{pid}/request` | operator | database:path:db | Request review of a proposed response |
| `POST /api/v1/databases/{db}/investigations/{id}/proposals` | operator | database:path:db | Add an investigation proposal |
| `POST /api/v1/databases/{db}/investigations/{id}/resume` | operator | database:path:db | Resume a paused investigation |
| `POST /api/v1/databases/{db}/investigations/{id}/stop` | operator | database:path:db | Stop the investigation |
| `POST /api/v1/databases/{db}/investigations/{id}/unpin` | operator | database:path:db | Unpin an investigation |
| `POST /api/v1/databases/{db}/investigations` | operator | database:path:db | Start a database investigation |
| `POST /api/v1/databases/{db}/pressure-jobs/{id}/end` | operator | database:path:db | Mark the registered job finished |
| `POST /api/v1/databases/{db}/pressure-jobs` | operator | database:path:db | Register a job using the work budget |
| `POST /api/v1/databases/{db}/restore-tests` | admin | — | Request a restore test |
| `POST /api/v1/databases/{db}/review/first` | admin | — | Start a database review |
| `POST /api/v1/databases/{db}/review/gate/{id}/approve` | admin | — | Approve a review gate |
| `POST /api/v1/databases/{db}/review/runs/{id}/cancel` | admin | — | Cancel a review run |
| `POST /api/v1/databases/{db}/review/runs/{id}/pause` | admin | — | Pause a review run |
| `POST /api/v1/databases/{db}/review/runs/{id}/resume` | admin | — | Resume a paused review |
| `POST /api/v1/databases/{db}/review/runs/{id}/viewed` | viewer-write | — | Mark a review result as seen |
| `POST /api/v1/databases/{db}/runbooks/compile` | operator | database:path:db | Compile a runbook for review |
| `POST /api/v1/databases/{db}/runbooks/{id}/retire` | admin | — | Retire a runbook |
| `POST /api/v1/databases/{db}/runbooks/{id}/sign` | admin | — | Sign a reviewed runbook |
| `POST /api/v1/databases/{db}/runbooks/{id}/versions` | operator | database:path:db | Save a new runbook version |
| `POST /api/v1/databases/{db}/runbooks` | operator | database:path:db | Create a runbook |
| `POST /api/v1/databases/{db}/workload-packs` | operator | database:path:db | Import a workload pack |
| `POST /api/v1/derived-settings/{key}/pin` | admin | — | Keep the chosen value for a derived setting |
| `POST /api/v1/derived-settings/{key}/unpin` | admin | — | Allow a setting to be derived again |
| `POST /api/v1/emergency-stop` | operator | database:query | Stop changes on the selected scope |
| `POST /api/v1/explain` | operator | database:query | Inspect a query plan |
| `POST /api/v1/facts/{id}/confirm` | operator | database:query-or-only | Confirm the recorded fact |
| `POST /api/v1/facts/{id}/expire` | operator | database:query-or-only | Expire an outdated fact |
| `POST /api/v1/facts/{id}/reject` | operator | database:query-or-only | Reject an incorrect fact |
| `POST /api/v1/facts` | operator | database:query-or-only | Record a database fact |
| `POST /api/v1/findings/{id}/suppress` | operator | database:query | Hide a finding with a reason |
| `POST /api/v1/findings/{id}/unsuppress` | operator | database:query | Restore a hidden finding |
| `POST /api/v1/first-look/recheck` | operator | fleet-wide | Repeat the catalog scan |
| `POST /api/v1/inbox/seen` | viewer-write | — | Mark current Inbox work seen |
| `POST /api/v1/incidents/{id}/resolve` | operator | database:query | Record an incident resolution |
| `POST /api/v1/llm/budget/reset` | admin | — | Reset the model budget |
| `POST /api/v1/llm/models` | admin | — | Discover models using temporary connection details |
| `POST /api/v1/llm/test` | admin | — | Probe the current AI service |
| `POST /api/v1/managed-changes/{id}/approve` | operator | database:query | Approve a managed service change |
| `POST /api/v1/managed-changes/{id}/reject` | operator | database:query | Decline a managed service change |
| `POST /api/v1/mcp/databases/{database}` | self-auth | — | Handle an MCP request scoped to one database |
| `POST /api/v1/mcp/tokens` | admin | — | Issue a personal MCP key |
| `POST /api/v1/mcp` | self-auth | — | Handle an authenticated MCP request |
| `POST /api/v1/migrations/lint` | viewer-write-or-token | — | Review proposed migration SQL without executing it |
| `POST /api/v1/notifications/channels/{id}/test` | admin | — | Send a test to the saved destination |
| `POST /api/v1/notifications/channels` | admin | — | Test and save a notification destination |
| `POST /api/v1/notifications/mutes` | admin | — | Mute selected notifications |
| `POST /api/v1/notifications/rules` | admin | — | Create a notification rule |
| `POST /api/v1/onboarding/setup` | admin | — | Record onboarding progress |
| `POST /api/v1/plans/{id}/approve` | operator | database:query-or-only | Approve the reviewed plan |
| `POST /api/v1/plans/{id}/cancel` | operator | database:query-or-only | Cancel an active plan |
| `POST /api/v1/plans/{id}/reject` | operator | database:query-or-only | Decline the plan |
| `POST /api/v1/plans/{id}/resume` | operator | database:query-or-only | Resume an interrupted plan |
| `POST /api/v1/plans/{id}/steps/{step}/approve` | operator | database:query-or-only | Approve the selected step of a plan |
| `POST /api/v1/policy-exceptions` | admin | — | Record a policy exception |
| `POST /api/v1/policy-sets/import` | admin | — | Import a policy set |
| `POST /api/v1/policy/proposals/{id}/ratify` | admin | — | Ratify a proposed policy |
| `POST /api/v1/policy/proposals` | operator | fleet-wide | Propose a policy change |
| `POST /api/v1/restart` | admin | — | Request a sidecar restart |
| `POST /api/v1/resume` | operator | database:query | Resume changes after an emergency stop |
| `POST /api/v1/setup/skip` | admin | — | Skip the selected setup step without raising permissions |
| `POST /api/v1/sre/autonomy/bench-results` | admin | — | Upload signed benchmark results |
| `POST /api/v1/sre/autonomy/bench-runs` | admin | — | Start an incident automation benchmark |
| `POST /api/v1/sre/autonomy/downgrade` | operator | database:query | Reduce automation authority |
| `POST /api/v1/sre/autonomy/evaluate` | operator | database:query | Evaluate incident automation readiness |
| `POST /api/v1/sre/autonomy/game-days` | admin | — | Record an incident practice exercise |
| `POST /api/v1/sre/autonomy/outcomes` | operator | database:query | Record an automation outcome |
| `POST /api/v1/sre/autonomy/proposals/{id}/approve` | admin | — | Approve an incident automation proposal |
| `POST /api/v1/sre/autonomy/proposals/{id}/reject` | operator | database:query | Decline an incident automation proposal |
| `POST /api/v1/sre/autonomy/revalidate` | admin | — | Revalidate automation evidence |
| `POST /api/v1/sre/autonomy/reviews` | operator | database:query | Record an incident automation review |
| `POST /api/v1/sre/autonomy/rollouts` | admin | — | Start an automation rollout |
| `POST /api/v1/sre/change-events` | self-auth | — | Record a signed system change |
| `POST /api/v1/sre/sli/{name}` | self-auth | — | Report a service indicator |
| `POST /api/v1/sre/slos/{name}/samples` | admin | — | Record service objective samples |
| `POST /api/v1/users/{id}/identity-pin/reset` | admin | — | Reset a user's pinned external identity |
| `POST /api/v1/users/{id}/oidc-link-grant` | admin | — | Issue a one-time identity linking grant |
| `POST /api/v1/users/{id}/password-reset` | admin | — | Reset a user's password |
| `POST /api/v1/users` | admin | — | Create an application user |
| `PUT /api/v1/agent-classifications/{database}/columns` | operator | database:path:database | Classify columns for agent access |
| `PUT /api/v1/agent-environments/{database}` | admin | — | Change the database environment used for agent policy |
| `PUT /api/v1/auth/password` | viewer-write | — | Change the signed-in user's password |
| `PUT /api/v1/config/databases/{id}` | admin | — | Set database overrides |
| `PUT /api/v1/config/global` | admin | — | Save shared settings with a generation check |
| `PUT /api/v1/config` | admin | — | Save configuration changes |
| `PUT /api/v1/databases/managed/{id}` | admin | — | Update a managed database connection |
| `PUT /api/v1/databases/{db}/backup` | admin | — | Record who backs up the database |
| `PUT /api/v1/databases/{db}/disk-size` | admin | — | Record available disk capacity |
| `PUT /api/v1/databases/{db}/permission` | admin | — | Save the reviewed permission level |
| `PUT /api/v1/mcp/tokens/{id}/toolsets` | admin | — | Choose tool groups for an MCP key |
| `PUT /api/v1/notifications/channels/{id}/quiet-hours` | admin | — | Set a destination's quiet hours |
| `PUT /api/v1/notifications/channels/{id}` | admin | — | Update a message destination and its database scope |
| `PUT /api/v1/notifications/rules/{id}` | admin | — | Update a delivery rule |
| `PUT /api/v1/policy-sets/{name}` | admin | — | Replace a named group of policies |
| `PUT /api/v1/settings/plain/{key}` | admin | — | Save one everyday setting after checking its previous value |
| `PUT /api/v1/users/{id}/database-grants/{database}` | admin | — | Grant one user access on a database |
| `PUT /api/v1/users/{id}/role` | admin | — | Change a user's account role |
| `PUT /api/v1/users/{id}/status` | admin | — | Enable or disable a user |

<!-- END API ROUTES -->
