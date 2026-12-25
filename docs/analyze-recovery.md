# When pg_sage holds an ANALYZE

A large load can leave the planner without up-to-date statistics. pg_sage can propose a
refresh and check the result on one regular table or one partition leaf. It uses the
existing approval and execution policy. This feature grants no additional permissions.

## Check what happened

Start with `pg_sage_sidecar plan --database D --json` for the intended database. Open
the finding, decision and action history for that same database. A queued approval,
a held recommendation, an executed action and a measured result have different meanings.

- **Observation or shadow** means no SQL is due from this decision. Check enrollment and
  earned autonomy for the analyze class. An observe-only member receives a limited sweep.
- **Needs approval** means a person must review the exact database, table and change.
- **Missing maintenance privilege** means the owner should check the acting role on
  that table. A monitoring role may lack rights to maintain an application table.
- **Capability unverified** calls for a check of the acting connection, catalog access
  and statistics collection. Refresh the finding before another approval.
- **Table changed** means you should refresh the finding and review its current target.
  Recreating a table under the same name gives it a new PostgreSQL object ID.
- **Above size limit** calls for a review of the load and maintenance window with the
  owner. The configured cap uses the live table size including TOAST, in MiB.
- **In cooldown** means you should check the recent action on this database and table.
  Wait for the cooldown or active action to finish.
- **Multiple or inherited targets** need separate review. A parent refresh may visit
  many children. Ask the owner to plan the whole-tree operation separately.
- **Completion unverifiable** calls for a check of concurrent refreshes, recent resets
  and missing counters. The action may have run. Inspect the receipt before a retry.

The usual owner paths apply on [PostgreSQL 14](https://www.postgresql.org/docs/14/sql-analyze.html),
[15](https://www.postgresql.org/docs/15/sql-analyze.html) and
[16](https://www.postgresql.org/docs/16/sql-analyze.html). On
[17](https://www.postgresql.org/docs/17/sql-analyze.html) and
[18](https://www.postgresql.org/docs/18/sql-analyze.html), an existing table-specific
`MAINTAIN` grant can also suffice. PostgreSQL can skip an unauthorized table while
returning a command tag. Keep the observing and acting roles separate where configured.

## How to read a receipt

The executor checks the physical approval target and repeats the live checks on the
connection that runs the command. New stale-statistics findings include a relation ID
when the collector supplied one. Older findings have no historical ID to compare.
They still require an exact current target and any existing pinned approval. When a new
observation first supplies an ID or the ID changes, the recommendation can receive a
new revision. Review it again if prompted. Updated row counts alone keep the existing
approval.

The action record's `before_state` includes `effect_target` and `analyze_admission`.
For an executed command, `analyze_execution` contains the manual counters and timestamps
used to check completion. A confirmed receipt requires one new manual refresh on the same
physical relation during the statement window. A changed database statistics epoch, a
restart, or an overlapping automatic refresh prevents that conclusion. A missing receipt
provides no new evidence. Previously settled outcomes stay as recorded.

The separate outcome compares `n_mod_since_analyze` before and after the refresh. A
reduction of at least half meets the existing improvement threshold. A zero baseline is
insufficient to measure a reduction. An unconfirmed execution earns no neutral or
improvement credit. These measurements cannot establish faster queries or restore the
previous planner statistics. Check a later collection for the original finding.

The existing channel rules determine delivery. Routine execution belongs to the daily
digest by default on eligible channels. A successful channel test confirms the test
message only.

See also [command-line triage](cli.md), [fleet enrollment](fleet.md) and
[configuration](configuration.md).
