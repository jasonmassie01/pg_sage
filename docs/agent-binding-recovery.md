# Why pg_sage stopped an agent at the environment check

A coding agent can be blocked even when its own account permits production.
pg_sage uses the stricter limit from the agent principal and its profile.
A staging profile still applies when the principal can reach production.
The denial identifies the limiting policy and the target's effective
environment. If both limits are equal, it names both.

A clone receipt records which resource pg_sage created. For example, if
that receipt expires on a branch, the agent can see a message like this.

> No active clone receipt could be verified for this branch. The profile
> limit is stage. This target follows production rules.
>
> Ask the owner to check the branch's clone record and expiry before retrying.

Use a verified database within your limit if you need to keep working.
Switching labels to get past a denial can hide a production target.

## Check the cause

An authorized operator can inspect the current evaluation with
`GET /api/v1/agent-environments/{database}`. Open this view privately.
It can include connection targets, identity snapshots, conflicting
registrations and who requested a change.

| What pg_sage found | What to check |
| --- | --- |
| Missing active receipt | Check the owner's clone record, readiness and expiry. |
| Receipt names a different resource | Compare the live branch and the receipt's resource. |
| Conflicting labels | Check for a copied database, a standby or two aliases of the same database. |
| Identity changed | Compare the current database and connection target with the original binding. |
| Only a connection target is known | Check the provider resource or cluster identity. |
| No verified label | Have the owner confirm the actual environment and target. |
| Missing source or registration | Have the operator restore it and repeat the check. |
| Pending review | A different admin must review the same proposed label while it is current. |
| Expired review | Confirm the target before a new request. The old approval no longer counts. |
| Target exceeds the effective limit | Choose a verified database within the limit. |

A label request alone never changes the environment. A pending request
that would still exceed the limit cannot unblock this agent. The
[existing review rules](agent-governance.md#environments) still apply.
An expired request appears as `approval_expired` in `reasons`. The
`pending` field is reserved for a current request.

## Confirm recovery

Check the current `effective`, `verified`, `critical` and `reasons` fields.
For a non-production target, confirm that its live identity matches the
stored binding. A branch also needs a matching active receipt. The next
successful reconciliation can then close the critical finding. An owner
can also deliberately retain production rules by confirming the current
database as production. This may close the finding while the agent remains
blocked by its profile.

A failed read, weak identity, unverified label or reset to a default
production label does not prove that an earlier branch problem is fixed.
A prior label conflict needs a fresh comparison of the physical identity.
Repeated checks update a single open finding for that registration.
If a connection moved to another database, pg_sage cannot clear a finding
on a previously monitored database it can no longer reach.

The environment check is only one gate. A successful check does not grant
permission to execute a change. New agent messages and the text of newly
written findings omit raw identities. Existing historical records and
notifications are not rewritten.
