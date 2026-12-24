# Verify temporary clone cleanup

Use the receipt ID in the clone reaper warning to identify the affected job.
A provider can accept a deletion request before it removes the resource.
A `destroyed` receipt records the provider's acknowledgment. A separate,
read-only check can confirm that the resource is gone.

## Respond to a warning

1. In the control database for this deployment, look up the receipt by ID
   using a read-only account. Check its purpose, expiration, status and
   update time. Keep the provider reference and resource labels private.
2. In the approved provider account, check the resource by its recorded
   reference. Verify the project or region, original ownership metadata,
   creation time, and the provider's operation history. A matching display
   name alone cannot distinguish the original from a replacement.
3. Follow the matching action below. Resolve conflicts with the current
   owner. Leave any replacement and its deletion protection intact.

| Observed state | Safe next step |
|---|---|
| `absent` | The provider reported the exact target missing. No further delete is needed. |
| `deleting` | Check operation progress. Avoid duplicate deletion requests. |
| `present` | Check the original delete event and resource generation with the owner. |
| `identity_mismatch` | Stop. Reconcile ownership and protection before taking any action. |
| `pending_create` | Check progress of the original Cloud SQL clone request and its labels. |
| `unavailable` | Restore read access or retry the check. The outcome is unknown. |

A confirmed `present` observation on a recently closed, expired receipt
results in an operator warning. The reaper leaves the closed record intact.
It never sends a delete, modifies tags, changes protection or adopts a
resource in response to this observation. Use the provider's billing and
operation records to verify costs and final removal.

## What runs automatically

The sidecar leader runs the configured clone reaper at startup and every
ten minutes for rehearsals and drills. The active pass still uses purpose
and expiry, or the existing dead-holder rule. A live owner can release its
own clone through the original receipt. A stale owner cannot repeat a
teardown after cleanup or take over a different holder's receipt.

A creation reply may arrive after a worker has already inspected the
receipt. If the worker has claimed or removed that clone, the late
caller stops. If the worker found nothing at expiry and the clone only
appears afterward, the caller still attempts immediate cleanup. It
locks the original unbound receipt and checks for competing ownership.
A failed receipt stays closed. A failed immediate cleanup therefore
needs operator verification.

A durable `destroying` claim precedes the provider call. Cleanup locks that
specific claim and skips concurrent workers. Conflicting live references
in the same adapter and provider scope, newer owners and pending receipts
with colliding generated names block teardown. If the process dies, the
transaction releases the claim lock. A later pass can recover the receipt.
The worker keeps one control database connection during a teardown, with
a one-minute background delete timeout. Owner-initiated calls retain their
own deadline and the provider's bounds.

If the control database cannot confirm ownership, even a live caller
stops before deleting. Restore control database access and check the
receipt. The worker can resume eligible open receipts. An unbound
receipt also requires a provider that supports lookup by name.

For an adapter with an exact read, an already absent or deleting target
needs no additional delete. After a timeout, an exact missing result can
close the receipt. If that read fails, the record stays `destroying` for
a later pass. When the parent context has already ended, the next pass
performs the check. A failed name lookup alone never confirms deletion.

## Read-only coverage

`Reaper.VerifyCleanup(ctx)` is the internal read-only operation. `Reap` also
runs it and returns its result in `ReapReport.Cleanup`. It reads only closed
receipts under the exact deployment, adapter, scope and purpose. The
database clock must show that the receipt has expired and that the
acknowledgment is at least ten minutes old. The later of expiry and
acknowledgment must be within the last hour. Receipt ID breaks time ties.

The check reads up to eight of the newest eligible receipts per pass.
Each lookup has a five-second limit and the pass has a ten-second limit.
A larger backlog, an interrupted page or an unavailable provider read
sets `limited`. An incomplete page cannot establish that all clones are
gone. The report returns the receipt ID as a decimal string and a state.
It omits provider resources, raw errors, labels and credentials.

The existing sidecar logs confirmed orphans through its per-deployment,
per-receipt lookup warning. Repeated passes share that key for the life
of the process. Restarting the process can emit the warning again.
The check does not scan the complete provider inventory or historical
receipts. A sustained backlog can exceed its window. A silent log is
insufficient evidence of cleanup.

| Adapter | Evidence used |
|---|---|
| Neon | Exact branch ID and expected name. Default or protected branches are refused. |
| Amazon Aurora | Cluster ID, receipt tag, deletion protection and cluster status. |
| Amazon RDS | Instance ID, receipt tag, deletion protection and instance status. |
| Azure | Exact server identity, receipt tag, creation stamp when recorded and state. |
| AlloyDB | Exact cluster resource path, receipt label and state. |
| Cloud SQL | Exact instance name, receipt label, deletion protection and state. |

Cloud SQL has an existing recovery path for an interrupted creation.
Only the initial name recovery of an unlabelled `PENDING_CREATE` clone
can use that path. A previously ready or retried unlabelled instance
does not qualify. Branch renames and Cloud SQL label loss during inspection
are rechecked at the adapter's final ownership read.

DLE, the current Lakebase branch adapter, operator restore commands and
custom adapters without an exact state reader return `supported=false`.
Their existing provider-specific teardown and receipt protections remain
in effect. Verify removal in the provider or restore system. No new
provider permissions are granted.

## Verification limits

A read and a remote delete are separate operations. An external change
after the last ownership read can still race a provider without a
conditional-delete token. An exact replacement carrying copied ownership
metadata can also be indistinguishable when the provider lacks a recorded
generation. A provider's canonical project or region is checked against
the recorded scope when configured. Legacy opaque scope aliases rely on
the exact scope stored in the control database. Escalate ambiguous
ownership rather than forcing cleanup.
