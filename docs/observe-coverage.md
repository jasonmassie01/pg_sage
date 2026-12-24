# Check the databases that have no permanent runtime

## Review visits from the Inbox

As a fleet admin, open **Inbox** without a database or tag filter. With zero or
one continuously monitored database, **Periodic visits** shows the first
observe-only registration to check. With more, look for these reviews among
the fleet's open requests. Choose **Open visit** on the card to inspect the
exact registration. If another review is listed, its name opens that record.
For the full list, open **Fleet → Discovered**.

Read-only visits check for exposed access about every 15 minutes. Review high
priority access findings with the owner first. An earlier finding still needs
a fresh check. A missed or incomplete visit cannot confirm safe access. A
request to review retention can be a proposal with no expiry date.

Opening a visit reads stored evidence. It never changes the database, extends
the expiry, adopts the registration or promotes it to continuous monitoring.
A policy change can [promote an observe-only member](fleet.md#observe-only-members).
The header's database controls apply to their named target.

## Read coverage through the API

`GET /api/v1/databases/discovered?view=coverage` is an admin-only metadata read.
It makes one query against the fleet control database. It never connects to a
member, promotes a database, runs a model or changes an expiry.

Use `&registration_id=42` to read one registration, including one outside a
truncated list. Reject duplicate or unsupported parameters, invalid IDs and
database-name filters with 400. A missing registration is 404. A metadata
outage is 503. Without a fleet control database the discovery routes are
absent and even a collection request returns 404. A viewer or operator
cannot enumerate registrations here.

## Read the result

- `as_of` is the snapshot time. `interval_seconds` is 900, the pause between
  rounds. `stale_after_seconds` is 1800. A stale reading may mean a long
  round. The age alone cannot diagnose the cause.
- `members` is bounded to 2,050 registrations. Enabled observe-only members
  precede enabled full members, then disabled registrations. IDs break ties.
  `truncated` signals omitted records. `partial` also flags incomplete evidence.
- `registration_id` is the exact decimal string for the current registration.
  Use it for links. `name` is the fleet name and `dbname` is the database name.
  A name alone cannot identify a registration after replacement.
- `discovery_id` is the exact decimal discovery row ID, only for a current
  matching link. `discovery_status` is its lifecycle state. The ordinary
  Discovered list adds `id_text` and `database_id_text` for this join. Use
  the existing admin routes for permitted discovery actions. Their path
  takes the discovery ID. Put the registration ID in the query parameter
  shown below to guard the action against relinking.
- `owner` is the current registered owner. `source`, `creator`, `set_name`,
  `registered_at`, `enrolled_at`, `first_graded_at` and `baseline_at` describe
  provenance and milestones when known. Missing metadata stays unknown.
- `tier` is `observe_only` or `full`. An enabled observe-only member is
  visited periodically and intentionally has no resident executor or pool.
  `enabled` and `tier` describe registration. A full registration alone
  cannot prove its runtime is healthy.

## Interpret a member

- `status` is `ok`, `unknown`, `never`, `stale`, `failed`, `unreachable`,
  `disabled`, `full` or `identity_mismatch`. The last three states never
  reuse an old exposure reading. `swept_at` and `sweep_status` describe the
  latest visit when known. `overdue` starts at the freshness boundary,
  including for a first sweep that has yet to arrive.
- `exposure_findings` is a count or null. A missing, failed or stale reading
  is never a clean zero. `last_known_exposure_findings` and `last_observed_at`
  preserve prior evidence separately. A failed visit cannot erase it. One
  previous count is retained on the control database. Evidence already lost
  before upgrading cannot be reconstructed. A later full clean check retires
  the old exposure. An incomplete zero cannot.
  If an older visit lacks an endpoint identifier and a registration edit
  followed it, its readings are withheld until a fresh visit. A verified
  discovery link still shows current adoption and expiry after the edit.
- `limited` means the exposure checks cannot establish complete coverage.
  `coverage_pct` is the share of expected exposure detectors that completed
  without degraded or truncated results. It is omitted without a real
  denominator. Older sweeps may report a count without coverage.
- `ttl_state` is `none`, `active`, `due`, `expired` or `adopted`. `expires_at`
  at or before `as_of` is expired. A future expiry within 24 hours is due,
  including exactly 24 hours. `ttl_review` flags a deadline or a still-current
  census proposal. The proposal must come from the newest completed census
  for a measured member. A subsequent change or replacement retires the
  proposal. A proposal alone does not set an expiry.
- `urgency` is `high`, `review` or `none`. `reason` explains the concern.
  `next_action` is `review_exposure`, `review_ttl`, `restore_access`,
  `inspect_sweep`, `verify_identity`, `await_sweep`, `check_coverage`,
  `open_runtime` or `none`. These are suggestions. They grant no permission.

Use `GET /api/v1/inbox?attention=true` on an admin's complete fleet view to
surface missed visits, access failures, exposure findings and expiry decisions.
An item carries an exact `attention.registration_id`. A scoped view cannot
acknowledge all members. No member name, owner or creator is sent by this source
to a caller without fleet administration rights. The source returns at most
200 tasks with high-risk exposures first. The count becomes a lower bound
when the inventory or task list was cut short, a registration conflicts, or
the read failed. A known failed visit is one task. Its measurement remains
unknown even when the count of tasks is complete.

## Act on the registration you reviewed

Use the two identifiers from the same member response. For discovery row
`9007199254740993` linked to registration `42`, the guarded routes are

```http
POST /api/v1/databases/discovered/9007199254740993/adopt?registration_id=42

POST /api/v1/databases/discovered/9007199254740993/extend?registration_id=42
Content-Type: application/json

{"hours":24}
```

Only an admin can take these actions. The transaction locks the discovery row
and its current registration. It verifies the link, endpoint, lifecycle state
and enabled status before applying the existing audited change. Extension
accepts 1 through 720 whole hours. Adoption clears the expiry and releases
the discovery trust restriction. Adoption does not itself raise trust.

The precondition is a single canonical positive decimal ID. A malformed or
repeated value is 400. A removed discovery row is 404. A changed, disabled,
relinked or ambiguous registration returns 409 without changing either row.
After a conflict, refresh and confirm the registration. Never fall back to an
unguarded retry. Legacy callers that omit the query retain their existing
behavior. A candidate has no registration and cannot use this precondition.
