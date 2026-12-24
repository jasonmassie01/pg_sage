# What changed since my last visit?

Use `GET /api/v1/outcomes?view=activity` to find decisions, reversals and
remaining recovery work. Viewer access is sufficient. The server reads only the
databases visible to the caller. It writes no receipt, spends no model budget
and performs no recovery. The response uses `Cache-Control: private, no-store`.

For example, a change runs at 08:00. You check the fleet at 10:00. At 11:00 the
verifier finds a regression. Ask for activity after the last visit.

```http
GET /api/v1/outcomes?view=activity&after=2026-12-20T10:00:00Z
```

That action will be in both `rows` and `outstanding`. After a complete visit
you can acknowledge the read. Later, the action will still be in `outstanding`
even if there is no more activity. A confirmed reversal removes it from that
list and can appear in `rows` as a recovery. Seeing it, resuming a plan, opening
a proposal or attempting a rollback does not resolve it.

## Request

- Use `after` for an exclusive RFC 3339 cursor. Preserve the full precision of
  `seen_at`, including fractional seconds. Encode a positive offset's plus as
  `%2B` or use UTC.
- Alternatively use `since` for an inclusive duration from `1s` to `9600h`,
  default `24h`. Neither time filter limits outstanding harm.
- `database` limits the read to one accessible database. The same grant and
  unknown-database rules apply as for the [execution ledger](api.md#get-apiv1outcomes).
- `limit` caps **each** list separately, from 1 to 10000, default 500.
- Pass each parameter once. Other filters, including `plan_id`, `verdict` and
  `evidence`, return 400 in this view so a filtered page cannot hide a problem.

## Reading the response

- `rows` contains one latest activity per action in the window, sorted by
  `activity_at` descending, database name ascending, then integer action ID
  descending. `outstanding` uses the same order across all retained actions.
  These lists can overlap. Deduplicate by database and `action_id_text`.
- Each row carries the execution ledger fields plus `action_id_text` and, when
  present, `plan_id_text` and `finding_id_text`. Use decimal strings for links
  and requests. JavaScript numbers can silently round large IDs.
- `activity_kind` identifies `executed`, `verdict` or `recovery`. `executed_at`
  stays the execution time. `decided_at` is the latest recorded verifier or
  step decision, including verification expiry. A newer inconclusive decision
  does not inherit an older success measurement. `recovered_at` requires a
  confirmed reversal with a recorded time. A recovery attempt alone may update
  `activity_at`. A later decision can also arrive after recovery.
- `outstanding` on a row and the human-readable `reason` identify a regression
  or an unconfirmed recovery. A conflicting success does not erase regression
  evidence. `rollback_state` also distinguishes `rollback_skipped` and
  `rollback_withheld`. A change with no direct rollback still needs review.
  An interrupted recovery has state `rolling_back` and a reason asking an
  operator to inspect the attempt. It cannot safely be repeated.
- `rollback_candidate` allows an operator to review a possible reversal on
  that database. Viewers always receive false. The normal rollback route
  rechecks permissions, safety, policy and object identity at execution time.
- `coverage.requested` and `coverage.read` are database counts. `errors` names
  up to 50 unreadable members. `coverage.from` is the effective window start.
  `coverage.missed` flags an invalid time horizon, missing event times, conflicting
  step links, clock disagreement, an uncertain writer or a standby. `truncated` and
  `outstanding_truncated` report actual page cuts, including fleet-wide cuts.
- `partial` includes those gaps, unreadable members and a fleet with no sources.
  Keep the available rows visible. Never show an all-clear or advance the
  visit when coverage is partial. Retry a failed read or expand a cut page.
- `coverage.through` is a conservative acknowledgement time. A complete fleet
  view can POST it unchanged as `seen_at` to `/api/v1/inbox/seen` once the page
  is visible, if it advances the previous time. A database filter cannot
  acknowledge the whole fleet. The server holds the time five seconds behind
  the request and source clocks and behind open writes to the ledger tables
  and older transactions by the same application and database user.
  Events in that overlap can repeat. This cursor does not guarantee delivery
  of intentionally backdated records or records removed by retention.

The execution ledger, MCP, CLI and metrics keep their execution-based totals.
The activity response deliberately omits `summary`.

## What backs a result

Use `measurement` to compare the values in the units of its `metric`. For
`mean_exec_time` the values are milliseconds per call. Before and after call
counts are decimal strings. Both counts are present only when the two recorded
means match the comparison that supplied the samples. Times refer to the
verification window. They do not establish the length of the baseline period.

One verifier can record a percentage without the underlying pair. A missing
number does not become zero. Invalid pairs, conflicting percentages or
measurements from another decision are withheld. A measured regression can
still need recovery even if its magnitude is unknown. Inspect the action
before deciding. The activity view omits free-form operator notes and the
raw evidence document.

For a pending result, `watch` reports monitoring separately from a timed
verification. A scheduled check needs an active, mutually linked verification
record with an ordered next check and deadline. A passed deadline means
`overdue`. It does not prove a rollback or a failed change. A pending
result with no confirmation of monitoring prompts a manual check.

For a single database see [how visit receipts are scoped](inbox-visits.md).
