# Failed plan rollbacks

When an approved change cannot be safely reversed, pg_sage halts the plan. It
keeps the affected step, action ID and verdict in the Inbox. A recorded rollback
failure stops automatic rollback retries, including after a restart.

## What to do

1. Open **Inbox** and select the rollback notice for the affected database.
   Failed rollbacks appear first. A plan and action number can recur in other
   databases, so keep the database name with the receipt.
2. Check the step timeline, action history and live object or setting. Someone
   may already have intervened. An earlier step can have improved before a
   later step prompted a rollback of both.
3. If a rollback is recorded, compare current performance to the pre-change
   baseline. Undoing a change alone does not prove the workload recovered.
4. Use the existing plan controls only after checking that recovery is safe.
   A recovery notice never grants approval, starts another attempt or adds a
   bulk decision.

## Receiving a page

Use an enabled **Page** rule or an `action_failed` rule on the intended
notification channel. A failed rollback is critical and bypasses mutes and
quiet hours. An `approval_needed` rule alone does not subscribe a channel to
these failures. A recorded reversal can instead request a workload check
through **Ask**. That check stays separate from grouped approval requests.

With the durable notification outbox enabled, the current leader on the
writable primary checks for recent missed pages. For 24 hours after a newly
recorded failed halt, it can reconstruct a missed page after a restart. It
schedules one outbox entry per incident per matching channel. New routes
can receive a still-current incident within that window. Older unmarked halts
are never backfilled. Unresolved plans remain in the Inbox beyond that day.

The worker checks the current database and action receipt again before
sending. A resumed or cancelled plan, a completed manual rollback, a changed
action link or a different database registration invalidates the pending
page. If verification is temporarily unavailable, the worker waits without
spending a delivery attempt. A delayed notice includes the original UTC
time so you can compare it with later operator work.

When changing database permissions or replacing a cluster, check the Inbox
for unresolved failures. A change in the database identity available to the
worker can suppress a pending page. On a full physical clone, give the copy
a distinct registration so it cannot inherit the original instance's alerts.

A provider may receive another attempt if it accepted a message just before
the worker lost its acknowledgment. The stable incident key lets providers
that support deduplication recognize the same alert. External delivery
depends on the configured route and the provider.

## API and agent readers

`GET /api/v1/inbox?kinds=plan_approval` and MCP `get_inbox` return the
same scoped recovery details. Check for `recovery` before rendering any
approval controls. Its `state` is `failed` or `reverted`, `step` identifies the
plan step, and `verdict` describes that step's measurement. Keep the optional
`action_id` as a decimal string. If it is absent, inspect the plan's timeline
before choosing any action. The item is always `actionable=false`.

The per-database plan source prioritizes failed rollbacks before its 200-item
limit. A capped source sets `lower_bound` and `truncated`. A smaller client
limit can truncate the displayed list while retaining an exact total.
