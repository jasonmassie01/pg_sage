# Undo a change from Inbox or History

Use **Undo** on the change that regressed. If you reached an old activity item,
open **Changes → History**, check the database and expand the executed action.
A queued proposal has no execution to reverse. Reject it from the approval view.

1. Match the database, action, and when it ran to the regression. Compare the
   measured result to the original goal. An update timestamp alone proves no benefit.
2. Read the rollback statement and its risk. An index reversal may add
   `CONCURRENTLY` to the stored text. A replacement has two steps. Check that
   the target is still right and review the full pair before you continue.
3. Explain why you are reversing it using 3 to 500 characters. Type the exact
   database name for a high-risk operation. Choose **Roll back** only when ready.
4. Check the same action in History. A completed rollback records the reversal.
   Confirm separately that the application's performance recovered.

### If the dialog stops you

- **Refresh and review** means the execution, registration or signed-in operator
  may have changed. Reopen the action. Never reuse the old confirmation.
- **Policy refused rollback** means the safety gate declined the request. Check the
  reported reason and the current stop, replica or provider state with an administrator.
- **Outcome unknown** means a response was lost or incomplete. Read the ledger
  before trying again. A committed change may still be in progress. If its result
  remains unclear, have the operator inspect the database and the execution audit.
- If an older hint removal cannot identify the exact hint text, the browser withholds
  Undo. Inspect the recorded hint and its owner before any manual intervention.

### API clients

Use an operator or administrator session with permission on the target database.
Read `GET /api/v1/actions/{id}?database={name}`. Confirm `record_kind` is
`executed`, the database name matches, and `ledger_key` equals `log:{id}`. Preserve
the ID as a decimal string. Do not convert a 64-bit ID to a JavaScript number.

Show the user `rollback_preview_sql` and `rollback_risk` along with the original
change. Use the higher risk for confirmation. If the opaque `rollback_review` is
missing, refresh. Do not submit a rollback without a current review.

```http
POST /api/v1/actions/42/rollback?database=orders
Content-Type: application/json
X-Sage-Surface: history
If-Match: "<rollback_review from the current response>"

{"record_kind":"executed","reason":"Checkout writes slowed after the index change"}
```

A successful reviewed response has status 200, `ok: true`, `status: "rolled_back"`,
the exact string `action_id` and `database`. Check every field. A 412 invalidates
the review. A dashboard request without its precondition gets 428. An ambiguous
or malformed review gets 400. Reopening after a server restart or a change of
serving process requires a fresh read. No review conveys permission.

Older clients that omit both the surface and the precondition retain the existing
operator endpoint. This path cannot detect changes since the client last read
the action. Upgrade those clients before relying on this guarantee. The browser
always uses a review and never retries on the legacy path.
