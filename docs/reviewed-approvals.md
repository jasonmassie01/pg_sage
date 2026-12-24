# Review a database change

Open **Changes** and choose the pending request for the database you intend to
change. From the Inbox or an issue, follow the request to the same review. Read
the exact SQL, affected objects, risk, evidence and recovery steps. Check who
proposed it. For a backend signal, check both the process ID and the start time.
PostgreSQL can reuse a process ID.

- **Approve and run** asks the executor to apply the change under current policy.
- **Approve for the next window** schedules it. Review the opening time and the
  scheduled list. Policy is checked again when the window opens.
- **Reject** records a reason against that proposal. If it changed while you
  were deciding, read the new one before deciding again.
- **Snooze** defers a request that still needs a decision. A backend signal in
  chat requires an immediate decision or a fresh review when the card expires.

If a request appears twice, the account changes or the displayed database is
wrong, reopen the current request. A shortcut or a deep link needs the same
review and confirmation as a button. Check **History** for execution and the
later verification result. If the change made things worse, see
[Undo a change](reviewed-rollback.md).

## A plan stops for reconciliation

Open the halted stage in **Changes**. Match its database, plan, stage, finding
and queue item before checking the ledger. A queue approval records permission.
Only a matching execution record and the live target can establish the result.

| Queue status | What to reconcile |
| --- | --- |
| `blocked` with “This step did not run” | The earlier attempt for the named finding. |
| `indeterminate` | The current step may have changed the database. |
| `executed_but_unrecorded` | The current step ran and its result was not recorded. |

The first case keeps `verification_status=not_started`. Its halt event records
`execution_status=earlier_attempt_unresolved` and `executed=false`. A blocked
status by itself can have other causes. Treat missing or conflicting receipts
as unresolved. A later ledger entry with identical SQL can be a separate run.

1. Stop retries. Ask the database owner to compare the original approval and
   attempt with the PostgreSQL logs, ledger and current object state.
2. Check earlier stages individually. A kept change remains in place unless
   its own reversal is confirmed. Cancellation does not undo applied work.
3. Resolve the outstanding attempt through the established incident procedure.
   Cancel this plan. An `interrupted_unknown` halt cannot be resumed.
4. If work remains, review a fresh proposal against current evidence. Never
   edit queue, plan or attempt rows to force a retry.

If the sidecar restarts while recording the halt, it can find a closed queue
item before the plan changes to halted. Let the leader reconcile that receipt.
Do not submit the same change during recovery.

## API clients

Use a signed-in operator or administrator with access to the target. The server
checks the caller on the decision request and records that actor. A card hash
identifies the proposal and grants no permission. Refresh after an account, role
or database change. An operator API token with read and approval scopes may
read and approve one card as its owner, subject to its database scope and the
remote risk cap. Agent tokens cannot approve. An authenticated chat decision
uses the linked operator or admin.

1. Read `GET /api/v1/approvals/{id}?database=orders`. Use one URL-encoded
   database name. In a fleet, always identify the database. Queue numbers
   are local to each database.
2. Match `card.database` and `card.queue_id` to the intended request. Show the
   full card. To approve, require a pending item and current readiness.
   `eligible: false` with `policy_detail.window_only: true` identifies the
   scheduling case. An unknown hold or risk needs investigation.
3. Echo the complete opaque `card.card_hash` from that read. Examples shorten
   hashes for readability. The list and detail APIs use the same fingerprint.
   The content hash in an [approval pull request](gitops.md) is separate.
4. Check the response against the same database and queue ID. A restart,
   database replacement or switch to another sidecar can invalidate an open
   card. On `409 content_changed`, fetch and review again. On `409 not_pending`,
   check the queue and history. Never silently drop the hash on retry.

### Approve or reject one request

```http
POST /api/v1/approvals/41/approve?database=orders
Content-Type: application/json

{"card_hash":"9f2c..."}
```

For rejection, supply a nonblank reason. A successful rejection returns
`ok: true`, `status: "rejected"`, `database` and `queue_id`. It runs no proposal SQL.

```http
POST /api/v1/approvals/41/reject?database=orders
Content-Type: application/json

{"reason":"The application already refreshes these statistics.","card_hash":"9f2c..."}
```

Legacy clients may send only `reason`. The server can then detect changes
between its own read and commit, but cannot compare with an earlier screen.
The rejection body must be a single JSON object of at most 16 KiB. Unknown
fields, duplicates, mixed-case keys, or an explicit empty or null hash return
`400 invalid_request`. Use the documented lowercase field names.

### Approve several safe changes

`POST /api/v1/approvals/bulk-approve` requires an administrator or a fleet-wide
operator. A database-scoped operator can review each change separately. Submit
1 to 50 distinct database and positive queue-ID pairs, each with its own hash.
With a single database the name can be omitted. Invalid items or duplicate
pairs return `400` before any item is decided.

```json
{"items": [{"id": 41, "database": "orders", "card_hash": "9f2c..."},
           {"id": 42, "database": "orders", "card_hash": "1b7e..."}]}
```

Each item gets an independent policy check, lease, execution and audit when
applicable. One refusal leaves the others eligible. Inspect every result in
request order and match both identity fields. The aggregate counts alone can
miss unresolved outcomes.

```json
{"results": [
   {"id": 41, "database": "orders", "status": "approved", "executed": true,
    "action_log_id": 311, "verification_status": "verified"},
   {"id": 42, "database": "orders", "status": "refused", "executed": false,
    "code": "not_eligible", "reason": "The policy gate declined this change."}],
 "approved": 1, "scheduled": 0, "refused": 1, "failed": 0}
```

| Result | Next step |
| --- | --- |
| `approved` with `executed: true` | Check the verification result and measured impact. |
| `scheduled` | Check `run_after`. Cancel in the scheduled list if needed. |
| `failed` | Inspect the execution failure before retrying. |
| `refused` | Read `code` and `reason`. Reopen the request if action is still needed. |
| `indeterminate` | Inspect the execution attempt. The change may have run. |
| `executed_but_unrecorded` | Reconcile the attempt before considering another change. |

Refusals include `not_found`, `not_pending`, `content_changed`, `not_safe_tier`,
`not_eligible`, `plan_step`, `internal`, `cancelled` and `time_budget`. Once 40
seconds elapse, remaining items receive `time_budget`. If the reply is missing,
incomplete or ambiguous, inspect the queue, attempt records and History before
any retry. A successful HTTP response alone cannot establish execution or benefit.

### Approve and change future behavior

`POST /api/v1/approvals/{id}/approve-and-allow` requires a signed-in human
administrator. The card must still offer `trust.allow_always` for its class.
Read [how class trust works](configuration.md#approve-once-allow-always)
before accepting unattended execution on that database.

```json
{"card_hash": "9f2c...", "family": "hygiene", "class": "analyze",
 "note": "Nightly statistics refresh has been reliable."}
```

The optional class and family must match the current card. Limit `note` to
2,000 bytes. A mismatch or long note returns `400`. A missing ledger or a
withdrawn offer gives `409`. Unavailable trust metadata gives `503`. A token
cannot grant autonomy.

The action approval and promotion have separate outcomes. The change can
remain approved even if the promotion fails. Check `allow_always` before
assuming the class now runs unattended. On failure inspect `autonomy_error`
and, when present, `autonomy_code`. Possible codes include `conflict`,
`evidence_not_met`, `human_approval_required` and `ledger_error`.

```json
{"ok": true, "queue_id": 41, "database": "orders", "executed": true,
 "status": "approved", "allow_always": true, "autonomy_level": "L3"}
```
