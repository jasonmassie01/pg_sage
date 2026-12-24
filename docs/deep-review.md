# Deep Review preview

The default installation keeps grading on its existing schedule. Deep Review is off.
Enable the preview only in a disposable evaluation environment. It records a report
and, where evidence allows, a suggested index change. An optional handoff creates one
pending plan. A human must approve it through the existing plan controls. A model response
cannot approve a plan or issue production SQL.

## Upgrading from 2.6.2

Back up the control and metadata databases together. Keep the existing encryption
key available. Apply the normal startup migrations to both stores before opting in.
Check the last grade and existing approvals in the dashboard. A grade from 2.6.2
will have no investigation. Confirm the new scheduler has access to the history and
live catalog before enabling it for a test database.

Before 2.7.0, only verified autonomous index builds recorded which index they created.
2.7.0 drops an index only when it can prove the action built it, so it refuses to roll
back a CREATE INDEX for a finding that an older version ran any other way, for example
from the dashboard, the approval queue or a plan. This includes the automatic rollback
of such an action still being watched at the upgrade. The refusal reads
`no proof of index ownership`. A manual rollback is then recorded as `rollback_failed`,
and **Retry rollback** fails the same way. To remove such an index, check its name and
definition against the action record, then run `DROP INDEX CONCURRENTLY` on it yourself.

To return to 2.6.2, stop every sidecar and replace the `sage` schema in every database
that has one, including the metadata database, with its copy from the backup taken
before the upgrade. Restore only that schema in a monitored database, never the whole
database, or its application data rolls back too. pg_sage's writes after the upgrade
are lost. Changes 2.7.0 made to monitored databases remain, and the restored schema has
no record of them, so list them from the outcome ledger and unresolved
`sage.execution_attempt` rows before you stop. Never start 2.6.2 against a store that
2.7.0 has migrated: it starts without a warning and does not enforce 2.7.0's execution
attempts or plan approval bindings.

Use a disposable copy for the first evaluation. Setting `review.model_pass` to
`"off"` can retire existing model grants at the next evaluation. To stop new
investigations while leaving ordinary grading in place, disable Deep Review.

Apply the configuration below to the copy. Check its stage receipts,
follow the investigation link, and switch databases to confirm isolation. Leave
proposals off until an operator has checked the target, observation window and
recovery plan. When disabling Deep Review, inspect any open
plans separately. Turning off review does not cancel an already approved action.

## Configuration

The following example runs deterministic investigation without a provider. It uses
the existing database connection, trigger queue and telemetry retention policy.

```yaml
review:
  enabled: true
  model_pass: "off"
  deep_review:
    enabled: true
    discovery_enabled: true
    proposals_enabled: false
    clone_experiments: false
    schedule_days: 7
    max_active_investigations_per_database: 1
    max_steps_per_episode: 12
    max_tool_calls_per_episode: 20
    max_episode_seconds: 300
    max_tokens_per_episode: 100000
    max_investigation_age_days: 14
    history_profile: review_telemetry_v1
    live_profile: review_catalog_v1
```

The example sets the model pass to off explicitly. Its normal default is auto.
With an approved configured provider, auto can send a model-tier pack for review.
Review the provider, identifier hashing, request budget and retention settings first.
The configured database label remains visible even with identifier hashing enabled.
A provider may receive bounded history and live diagnostic summaries in addition
to the pack. See [provider inputs](security.md#sage-review-model-pass-and-provider-retention).
Identifier hashing requires a usable control database `encryption_key`. If the
identifier key cannot be loaded, the model stage stops before sending the pack.
Restore the control key and start a new review. The old failure stays on record.
Provider selection follows the existing Review routing. With no dedicated client,
the optimizer or general client can be selected. The separate fallback setting
controls a switch to the general client when a selected provider is unavailable.
A failed model pass remains visible beside deterministic advice.

Use deterministic discovery for the local preview. In eight synthetic cases it reached
the same query decisions as the adaptive local model with no provider calls. This is a
small comparison. Human correction effort and acceptance remain unmeasured.
For Gemini 4 Carbon through Google's direct OpenAI-compatible endpoint, automatic
tool reasoning uses low effort from the first capped review turn. Explicit choices
take precedence. The total output cap and the investigation budget still apply.

Review the suggested explanation against each citation. The checker can match facts
to the saved evidence pack and to individual typed reader receipts. A valid measurement
does not establish the proposed cause. A measured zero, an unknown share and an
unobserved window have different meanings. Unsupported figures may suppress a claim
or an entire report entry. Treat every retained hypothesis as a lead to investigate.

In **Issues outside the model ranking**, expand **Advisory model observations** for
the evidence behind a withheld suggestion. Check the source, time and scope before
deciding whether more investigation is warranted. Local scan counts alone cannot
exclude replica use. The typed readers calculate windowed ratios and trends independently.

The leader first polls two minutes after startup, then every five minutes.
A calendar or eligible event uses the existing trigger coalescing interval.
An ordinary grade does not start an investigation. Each database permits one active investigation.
The scheduler saves its grade and investigation together. A leader that stops after
the commit leaves a claim that a new leader can pick up on its next poll. A new
grade during an active investigation is recorded as inconclusive, with no extra
read or model budget. The active investigation retains its controls. The later
receipt remains available by run ID. A resumed investigation uses its original
grade, even if newer data has since been graded.
Each sidecar serves two episodes at a time across its databases. A lease, owner
and increasing revision fence stale workers. A restart may reclaim an expired
lease and must reread current telemetry. A changed model or reader invalidates
a pending decision. The configured limit for calls and tokens persists across
resumption. Pack creation and each generator consume one call each. One tool
call can run several bounded queries. Model runs reserve their maximum before
calling out, so a reserved token count can exceed actual billed usage.
The model reservation covers all samples, steps, reasoning tokens and tool turns.
If a leader dies or the job is paused after reservation, the next leader cannot
charge a second pass. A report the pass never finished then ends inconclusive with
`skip_code=model_pass_interrupted`, before any further reads.

## Evidence retention

While a review is active, local retention protects its current pack and the previous
pack identified by each completed refresh. A separate metadata store cannot see
the investigation directly. Upgrade both databases before enabling the preview.
The metadata store pins the exact saved pack in `sage.review_pack_hold`, scoped by
the history database ID and content digest. If that write fails, the review stops
before publishing the reference. The cleaner releases the hold one day after the
review deadline to allow for measurement and settlement. Normal pack retention
then applies. An investigation can still expire while observation continues.

## Reading the result

Open the database's **Review** page. The latest investigation can belong to an
older review than the latest grade. The page shows its run ID, deadline, remaining
budget, evidence window, stage results, suggestions and reasons for abstaining.
The HTTP grade response and MCP review reader include the same investigation.
The latest grade has its own trigger list. The investigation and its bookmarked page
show only the triggers consumed or grouped for that run. A record without trigger
receipts does not borrow the latest grade's explanation.
Each stage shows its last recorded attempt. Use its `ref` and `attempt` to match
the stored receipt. `elapsed_ms` measures wall time. A skipped stage reports a
`skip_code`. Failure details include `error_class` and `retryable`. A transient
read error may justify a fresh check under current authority and available budget.
It never grants a new attempt to execute a change.
When the read budget runs out, the coordinator records unstarted stages with
`skip_code=budget` in the same transaction as the inconclusive result. A finished
review with proposal submission turned off shows a disabled proposal. With submission
enabled, a review without a supported index change shows `not_applicable`. A pending
observation can still lead to a proposal after new evidence arrives.

After a terminal read failure the failed stage carries a safe error class. Unstarted
stages show `upstream_failure`. These receipts and the final state commit together.
An earlier report reused on a failed observation wake retains its own references.
A changed prompt, model or policy can end the run with `policy_changed` before reads.
If a clone request survived a restart without its outcome, the experiment is partial
with `missing_result`. Check the provider's cleanup record before starting a new one.
A request alone cannot establish allocation, success or cleanup.

An unavailable read is distinct from a database with no investigation.
A ratio of zero means a measured zero against a positive baseline. Unmeasured
comparisons have no ratio.

Use **Investigation link** to bookmark the current record. **Latest review** returns
to the current grade and the active investigation. Changing the selected database
clears the bookmarked run from the dashboard address.

To read an investigation directly, use
`GET /api/v1/databases/{db}/review/runs/{id}` with viewer access to that database.
Use the investigation's positive decimal `run_id`. JavaScript clients should prefer
`run_id_text` when present to preserve large IDs. The response is the same object as
`investigation` on the grade route, including only that run's linked plan and outcome.
Reading it leaves the viewed receipt and investigation state unchanged. A missing
investigation, a grade without an investigation or a run outside the database scope
returns 404. A malformed ID returns 400 and an unavailable read returns 503.

An administrator with access to the database can control an investigation by
POST under `/api/v1/databases/{db}/review/runs/{id}/`.

| Operation | Effect |
| --- | --- |
| `pause` | Move a queued, running or observation-waiting job to `waiting_operator`. |
| `resume` | Queue a held job or make an observation due for a fresh read. |
| `cancel` | Stop new work, invalidate the active reader and close its subscription. |

Pausing preserves the original budget and expiry, but a model pass it interrupts
is forfeit. A fresh claim rechecks the reviewer, database, history partition and
access. An operator cannot certify an observation by resuming the job. Stale
requests return HTTP 409.
Cancellation fences the old owner and interrupts its active reads.
Restarting with the preview disabled settles pending read jobs.
Stopping investigations prevents new submissions and approvals. Already approved work
remains with the plan engine and must pass its execution checks. Explicitly turning
`proposals_enabled` off also revokes the pilot's dispatch permission. At the next
eligible tick the engine voids an unstarted approval and records the reason. This
does not interrupt or reverse an effect already dispatched.

The initial comparison uses two adjacent completed UTC hours of hourly query rollups.
Each side needs at least ten calls and a measured pair without an epoch break.
The ratio divides recent mean execution time by the prior mean for the same query.
Among queries where the mean at least doubled, the review selects the one
with the most added execution time at the recent call count.

`added time = recent execution time − (recent calls × prior mean time per call)`

For example, a rise from 2 ms to 4 ms across 6,000 calls adds 12 seconds.
That takes priority over a rise from 0.1 ms to 1.1 ms across ten calls,
which adds 10 ms. Neither estimate establishes the cause or promises savings.
Ties favor the higher ratio, then the lower signed query ID. If no mean
doubles, the largest supported ratio is shown.

Both hours and any follow-up probe must belong to the same monitored database.
With no qualifying pair, the review waits for another hour, subject to the remaining
budget and deadline. The observation reuses the ordinary collector. It never
increases collection privileges or changes retention.
A 30-day subscription tracks the existing query rollups. Its identifier, source,
policy, start, expiry and observed hours are visible in the investigation. If the
reasoning task expires first, a later review can attach under the same authority.
Reattachment preserves the original clock and the earlier task's disposition.
A fresh read can find less coverage after a reset, gap or retention change.
A previously observed pair cannot authorize a later decision on its own.

A ratio of at least two prompts a check for an active regression issue and a
matching optimizer recommendation that names only that signed query ID. Index
findings can name several statements that use a table. Those shared lists do
not establish which query could benefit. They remain advisory. An exact ID match
also does not establish a speedup. Check the actual plan and the effect on peer
reads and writes manually. The pilot measures the selected query.
A suggested index needs
matching forward and inverse SQL, a parsed identity, a live ordinary target table,
known columns and an unused index name. Conflicting table locks postpone advice
and block new approvals. If maintenance is the only obstacle before dispatch,
an approved step stays pending. The engine logs the wait and checks the evidence,
target and approver again on each tick. After the lock clears, the step may start
under the same approval. Waiting never extends the review deadline. An expired
review or changed target still voids the approval.
The revision binds the table OID and observed key definitions. The pilot supports simple concurrent
B-tree builds with one to four keys. The decision digest is an evidence reference.
Only a separately reviewed plan hash is eligible for approval. Workload mix, locks
and deployment changes remain plausible explanations for regression.

The goal is lower mean execution time per call. The watch also checks shared
buffer accesses per call, including both hits and reads. A rise above 10% vetoes
a speedup. A warm query can have zero physical reads before and after the change.
The watch compares up to 30 minutes on each side of the change and gives no
verdict before the window after the change is complete. New pilot decisions
require at least 15 samples and 30 calls on each side. An older decision that
specified 30 samples still requires all 30 samples and 30 calls on each side,
even if first submitted for approval after the upgrade. Check the signed plan
for the applicable threshold. The watch has a 60-minute deadline.
A missing baseline or insufficient observations cannot earn
a positive result. A measured speedup without a numeric forecast does not give
the model prediction credit.

## Operator decision

To exercise the pilot in a disposable environment, set `proposals_enabled` to true.
A concluded review with a complete grade and a supported decision can then submit one
pending index plan. Open **Review** and follow **View plan**. Inspect the target,
query ID, evidence, expected effect, workload constraints, verification window and
recovery conditions. Use **Approve the stage** or **Reject plan**. No approval
creates a general permission. A later execution still checks the database, policy,
action identity and recent measurements. Repeating the handoff returns the original
plan, including a rejected decision.

The engine checks current access again at dispatch and before it changes the database.
The person who approved the plan and any separate step approver must still qualify.
A session decision follows the original account even after logout. Replacing an
account under the same numeric ID invalidates that decision. A bearer decision also
requires the same active operator token, scope and target. If the authority store
refuses access or an older pilot lacks a credential receipt, the change stops. If the
authority or history store cannot be read, the approved plan waits and the engine
checks again on each tick until the evidence expires.
Inspect the reason and obtain a fresh decision from a currently authorized operator.

A partial grade, an expired measurement or a changed finding requires fresh evidence.
A change to a key, table or plan invalidates the earlier decision. The plan's evidence
expires no later than one hour after the measurement check. The Review page displays
the linked queue and action IDs, step, verdict and available measurement. A pending
watch has no confirmed benefit. An inconclusive watch does not establish a regression
or a gain. Approval permits guarded compensating removal of the newly built index
if verification shows a regression. It never permits retirement of an existing index.

## Additional evidence

The internal reviewer can request a summary of 1 to 24 completed UTC hours.
A build with libpg_query also accepts an optional SQL selection. For example,

```json
{
  "hours": 2,
  "sql": "SELECT hours_ago, calls, mean_ms FROM review_hourly ORDER BY calls DESC LIMIT 2"
}
```

The parser compiles only approved numeric comparisons, ordering, projections
and aggregates on `review_hourly` or `review_coverage`. These are scoped virtual
views over existing rollups. The database never runs submitted text. Reads use a
read-only transaction with a four-second statement timeout and a 500 ms lock timeout.
Each query permits at most five fields, three comparisons and eight output rows.
More than 16,384 source rows or 4,000 result bytes makes the result unavailable.
Receipts include the canonical query, its fingerprint, requested and observed
coverage, missing hours and a digest of the inputs. Raw application rows and
original workload SQL are excluded. Check workpack completeness,
producer coverage and the timestamp of the actual measurement before drawing
conclusions. A healthy grade cannot certify that every generator ran.

The model can request a bounded snapshot of locks, vacuum or local index use, or a
comparison against the previous 24 hours. A live reading cannot establish earlier cause.
The report separates plan changes, row counts, temporary writes and shared reads.
Three consecutive days of increasing estimated dead tuples warrant investigation.
The trigger forecast uses the median positive change in consecutive daily estimates
since the last missing day. It divides that change by 24 and adds the expected growth
during the configured naptime plus a one-hour margin to the proposed trigger. A gap
or a declining count cannot establish gross churn. Verify worker availability,
vacuum runtime and bursts against the estimate before changing table settings.
Replica-only use, a reset or missing intervals can invalidate retirement advice.

Unpriced model runs make the total cost unknown. Inspect the model request stages for
the selected model, prompt version, SHA-256 digests of each logical request, tool
policy and limits. The selected client is pinned by `provider_sha256`. When supplied,
the provider's model and system fingerprint produce `response_revision_sha256`.
A missing fingerprint cannot prove a stable alias. Changes to provider settings
invalidate pending work. Treat any alias, tool, prompt or provider change as
unqualified until independently evaluated. Advisory investigations remain visible
on the scorecard but cannot earn or drop legacy execution authority. The pilot
always requires human approval.

The existing G-M1 execution grant is checked against the configured model name,
database, action and latest approval. Its evaluation expires after one hour. The
grant cannot detect a provider changing the model behind an unchanged alias. Keep
mutable aliases out of delegated execution. If the revision, prompt or tool policy
changes, retire the existing grant and evaluate the pinned version on fresh cases
before granting it authority. A Deep Review receipt cannot extend a G-M1 grant.

## Clone comparison

`clone_experiments` is a separate opt-in. It requires a configured clone provider,
a separate control database, a per-database compute rate and a positive hourly clone
quota. The full-copy restore adapters (`rds_restore`, `cloudsql_clone`,
`alloydb_restore`, `azure_restore`) cannot finish within a review episode and are
refused before any clone receipt is written. Only enable it with a disposable, isolated
clone service approved for this database. Its resource and data-handling costs can be
material.

One supported statistics candidate may compare a baseline, a refresh at the existing
target and a refresh at a higher target. All operations occur on the clone in a
rollback-only transaction. The limit is two minutes or the remaining configured time,
whichever is shorter. The heap limit is 64 MiB. Check the receipt, clone age, cleanup,
row-count errors and limits. An improved estimate alone says nothing about latency.
An incomplete cleanup suppresses the draft. Reconcile the clone receipt before retry.
Writes to the live table during the run are tolerated while its size and estimated rows
stay within 5%; a changed relation, column or statistics setting discards the result. A
probe that matches no rows on the clone is inconclusive.
The refresh and target change remain advice and require their own authorization.

## Evidence and recovery

The migration adds current producer receipts, investigation state, per-attempt stage
receipts, pending observations, queue requester references and execution attempts.
It does not manufacture Deep Review records for old grades. Category grading counts
all issues before taking a bounded set of citations. Missing, expired or incomplete
producer receipts cannot clear a category. New table snapshots include relation
IDs. Older snapshots lacking IDs yield unknown deltas. Index history requires
matching endpoint and live OIDs, a known statistics epoch and checks on snapshot
gaps. Local history cannot establish replica usage, failover continuity or every
between-sample event. Never retire an index solely on the preview result.

Inspect unresolved `sage.execution_attempt` rows before retrying a change. Compare
the original operation, approved revision, pre-state, current object identity
and action record. Lost acknowledgement can leave an indeterminate result.
An absent ledger entry is insufficient reason to retry. Restoring a statistics
target cannot recover previous planner samples or undo earlier workload effects.

An unresolved attempt blocks another change on the same target. Preserve that protection
while the outcome is uncertain. A missing acknowledgement, a timeout or a quiet
[activity view](https://www.postgresql.org/docs/17/monitoring-stats.html) cannot prove
failure. Query text can be truncated. The
[monitoring role](https://www.postgresql.org/docs/17/predefined-roles.html)
`pg_read_all_stats` alone grants no authority to change the ledger.

1. Pause new work on the affected database. Ask its authorized operator to confirm
   which workers, queued actions and sessions might still finish. Preserve the original
   plan, approval, attempt and action records before any recovery.
2. With read access to the ledger, identify the attempt without exporting SQL or secrets.

   ```sql
   SELECT id, database_name, effect_kind, source_action_id, action_id, state, started_at
   FROM sage.execution_attempt
   WHERE state IN ('indeterminate', 'executed_but_unrecorded')
   ORDER BY started_at, id;
   ```

3. Match the database registration and object identity, operation, pre-state, approved
   revision, action ID, timestamps, and audited database outcome. Include reconnects,
   rollbacks and work already in flight. Matching SQL text alone is insufficient.
4. Let the executor reconcile the outcomes it can establish. Confirm its recorded
   reason and the resulting catalog state before resuming. An attempt still awaiting
   proof stays open, even when another change would be convenient.
5. For other cases, 2.7.0 has no general settlement command. Escalate to the database
   owner under an audited recovery procedure with explicit write authorization and an
   independent review of the evidence. Do not clear a row just to permit a retry.
   Record the incident, decision, actor and verified result. If any evidence is missing,
   keep the affected work paused and the attempt unresolved.

## Qualification limits

This preview has no standalone upgrade rehearsal, automatic index retirement,
production statistics refresh or unrestricted query tool. An eligible later observation
uses a fresh decision pack when its hour changes. Both digests remain in the refresh
receipt. Earlier advisory and model results describe their original window. The handoff
becomes inconclusive when the remaining budget cannot cover a refresh.
An expired investigation can be followed by a fresh review of retained history.
No temporary observation collector is provisioned. Tests use disposable
databases. Operator effort, managed providers and sustained production benefit
require independent qualification.

To try a review on synthetic orders data, follow `scripts/senior-dba-demo/README.md`
in the source tree. The walkthrough exercises investigation and review without approving
the proposed change. Performance under load, provider compatibility and the full release
test matrix require separate checks.
