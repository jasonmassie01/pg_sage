# Stop pg_sage changes and resume safely

Use **Stop changes on orders** when pg_sage should stop making changes on
`orders`. PostgreSQL keeps serving your application and monitoring continues.
pg_sage blocks new actions and attempts to cancel work already in progress.

1. Check the database picker. Choose one database to stop just that database.
   **All Databases** affects the entire fleet, including future registrations.
   A tag narrows the view. It does not narrow a fleet stop.
2. Read the heading and the affected names. **Cancel** has initial focus.
   Press Escape to back out, or select **Confirm stop**.
3. Check the stop badge and the cancellation result. If cancellation is uncertain,
   check the running actions and their outcomes before resuming. A cancelled
   concurrent index build may leave an invalid index.
   See [Emergency Stop](security.md#emergency-stop).
4. When safe, select **Resume changes** on the same target. Review who stopped
   it and when. Confirming restores each database's execution policy. Eligible
   actions can start. To lift a fleet stop, choose **All Databases** and review
   the full scope. This can also release individual stops. With one database
   there is nothing to choose: **Resume changes** lifts a fleet stop too. If your
   grants show only some databases, ask an admin to lift a fleet stop.

A stop gets through with any number of dashboard tabs open: the tabs give their
connections back first. If no answer comes within 10 seconds, the page reads the
stop state again and says **All changes are stopped**, **Not stopped**, or
**Not confirmed** with the SQL to stop pg_sage in the database.

A change in the selected database, registration, account, permissions, or stop
can close a pending confirmation. Refresh and read the new state before deciding.
If the list is stale, the UI keeps Stop available and withholds Resume. When
a saved link points at a missing database, choose a current target explicitly.

## Requesting a reviewed resume

Use the current API and web bundle together. Authenticate as an operator or
admin with permission on the target. Normal database grants still apply.
Read `GET /api/v1/auth/me` and `GET /api/v1/databases`. Copy the current
account ID and role, registration key, stop key and timestamps exactly.
Treat the keys as opaque. Avoid converting timestamps through a format that
loses fractional seconds. The server attributes the action to the signed-in
account. A request body cannot grant permission.

A request for `orders` names it in both the query and the review. The values
below are illustrative. The response for a successful single release is
`{"status":"resumed","resumed":1}`.

```http
POST /api/v1/resume?database=orders HTTP/1.1
Content-Type: application/json
X-Pg-Sage-Resume: reviewed-v1

{
  "scope": "orders",
  "user_id": 47,
  "role": "operator",
  "targets": [
    {
      "name": "orders",
      "database_id": 8,
      "registration_key": "1ac34b860eab1e10ab11deca11125349db279024ec76609d94bddf6ceec6ead4",
      "stop_key": "281287c8-adcf-48e7-9b5e-d319b757194e",
      "stopped_at": "2026-12-18T22:03:00.000001Z"
    }
  ]
}
```

- Copy `database_id` even if it is zero on a standalone installation.
  `stopped_at` is the inventory's `emergency_stopped_at`.
- For a fleet review omit the database query parameter and set `scope` to
  `"all"`. Include every current database once. For running members include
  only `name`, `database_id` and `registration_key`. The server verifies
  these members and leaves their configuration untouched.
- When `summary.fleet_stopped` is true, include its exact `fleet_stopped_at`
  at the top level. `summary.emergency_stopped` can also mean an individual
  stop. If the only remaining stop covers future registrations, the reviewed
  release can succeed with `resumed` equal to zero. Verify the fleet badge
  clears. A reviewed release always needs a nonempty, current inventory.
- An operator cannot resume one database while a fleet stop is active.
  A missing stop key can mean the stop is still being saved. Refresh before
  deciding. Keep the stop in place if the inventory cannot be verified.

## Failure and retry boundaries

| Result | Next step |
| --- | --- |
| 400 | Correct the review. Check its version, actor, scope, keys and timestamps. |
| 401 or 403 | Sign in or contact an administrator for the required access. |
| 409 | Reload inventory and review the current stop and membership again. |
| 500, timeout or lost reply | Check the inventory, running work and audit trail before acting. |

A fleet release writes each member in its own transaction. A failure may leave
some members resumed. The sidecar checks the full roster and stopped member
versions before beginning a fleet release. Each database's stop, scope and
audit are then protected together under a row lock. A later SQL stop can
still arrive while another member commits. The fleet stop stays active on
a failed release. Reconcile the actual results before confirming any retry.
A change made through `sage.emergency_stop` may take a reconciliation cycle
to appear. A restart or database replacement requires a fresh review.

### Legacy clients

Authenticated clients that omit the version header and send no body or
`{}` retain the earlier direct resume behavior. That path skips the reviewed
identity and version checks. Omitting the database query parameter selects
the entire fleet. A versioned request with an empty body or `{}` is rejected.
The version header and review fields never replace authentication.

Older sidecars may ignore the new request fields. Confirm server support and
the presence of the inventory keys before using this protocol. Never retry
a rejected review by silently downgrading to a legacy request.
