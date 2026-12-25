# Sage Review: the rubric and the grade

Sage Review grades each monitored database against a named, versioned "well-run Postgres"
rubric. The grade is deterministic: code adds up checks pg_sage already runs, with no model.
Grading reads the monitored system and stores the result in `sage.review_run` and
`sage.review_grade`. A scheduled review can also create an investigation if you
enable the [Deep Review preview](deep-review.md).

- **When.** Once right after the database's first look (within minutes of registration),
  then every `review.grade_interval_hours` (default 24). Metric:
  `pg_sage_review_first_grade_seconds{database}`, the time from registration to the first
  grade (target under 10 minutes).
- **Where.** `GET /api/v1/databases/{db}/review/grade` (viewer) and the MCP tool
  `review_grade` return the latest grade, the previous one and the delta between them.
- **Switch.** `review.enabled` (default `true`).

The preview defaults off. Use a disposable environment. The compiler stores its
suggestions as advice. A separate opt-in pilot can submit one pending index plan for
human approval. The grade, investigation, decision and measured outcome are distinct.

## The rule that matters

A check that could not run is `unknown`. It stays in the denominator and adds nothing to the
numerator, so **a check that could not run can only lower a grade, never raise it**. A hidden
fact (a managed platform that does not expose backups, a producer that has not run yet, a
missing grant, a timeout, a degraded first-look check) is `unknown`, never `pass`.

## Check results

| Result | Counts | When |
|---|---|---|
| `pass` | full weight | The producer ran and found nothing open. |
| `warn` | half weight | Only info-severity findings, a pending restart, a drill pass older than 35 days, a major within 90 days of end of life. |
| `fail` | nothing | A warning or critical finding, a failed drill, a major past end of life. |
| `unknown` | nothing, stays in the denominator | The check could not run, with a reason. |
| `not_applicable` | leaves the denominator | The platform does not have the fact (for example the WAL archiver on RDS), or upgrade readiness on a major that is not near end of life. |

Every result carries the evidence it rests on: a finding (`finding:<id>`), a first-look
check (`first_look:<report id>#<rule>`), a drill (`drill:<id>`), a lint rule, or a setting.

## Grade arithmetic

- **Dimension score** = passed weight / applicable weight, in percent (warn counts half).
- **Coverage** = applicable weight that ran (pass, warn or fail) / applicable weight.
- **Letter**: A at 90 or more, B at 80, C at 70, D at 60, F below. Below 60% coverage the
  letter is `unknown` (null) and the score is still stored.
- **Critical checks**: a critical check that failed, or could not show that it passed, caps
  its dimension at D.
- **Overall score**: the mean of the scores of every dimension that has applicable weight,
  known or not. An unknown dimension's score already counts its unknown checks as nothing.
- **Overall letter**: `unknown` when fewer than four dimensions are known; otherwise the
  letter of the overall score, never more than one letter above the worst dimension's
  letter of score.

The overall counts unknown dimensions on purpose. If it averaged only known dimensions, a
weak dimension that dropped below 60% coverage would leave the mean and raise the grade.
A property test checks 10,000 random cases where the only change is checks turning unknown:
no score and no letter ever improves.

## Rubric `pg_sage-rubric/1`

[The rubric page](rubric.md) is generated from the same table (`go run ./cmd/gen_rubric`) and
published under CC BY 4.0, so other tools and people can grade against it.

Weights are in parentheses; **critical** checks cap their dimension at D. "Self-managed" is
`postgres` and `cnpg`; "cloud" is RDS, Aurora, Cloud SQL, AlloyDB and Azure.

| Dimension | Checks |
|---|---|
| Recoverability | WAL archive failing (3, critical, self-managed), WAL archive stale (2, self-managed), inactive replication slot (1), slow replication slot (1), backup stale (2, cloud), backup retention below policy (1, cloud), PITR window below policy (1, cloud), last passed restore drill (5) |
| Change safety | migration safety findings (2, needs `migration.activity_polling`), login roles without session timeouts AP-08 (3), serial columns (1, lint) |
| Workload and plan stability | query regression (3), plan regression (3), stale statistics (2), temp spill (1) |
| Schema | integer primary key (2), FK type mismatch (2), no primary key (2), timestamp without time zone (1), all from schema lint; duplicate index (2), redundant index (1), unindexed foreign key (2), from the first look |
| Capacity and cost | disk growth forecast (2), XID runway (3, critical), multixact runway (2), sequence runway (2), right-sizing (1, cloud, needs `cost.rates`; unknown without an open finding) |
| Security and access | agent posture AP-01 role attributes (2), AP-03 tables without RLS reachable by exposed roles (3, critical), AP-05 definer functions (1), AP-07 PUBLIC CREATE (2), AP-13 shared logins (1), AP-15 PUBLIC grants (2), AP-16 unmanaged logins (1) |
| Configuration | memory, WAL and connection advisor findings (1 each), checkpoint pressure (1), settings waiting for a restart (1) |
| Lifecycle | server major end of life (3, critical), extension drift (2), upgrade readiness (1, only for a major at or near end of life) |

Where each result comes from:

- **First look and agent posture**: the newest stored first look. `ok` passes, `finding`
  fails (warns when every item is info), `degraded` or a check that did not run is unknown.
  The first look runs at startup and on a re-check only, so a report that finished more
  than 7 days ago grades unknown: re-check it (`POST /api/v1/first-look/recheck`).
- **Findings** use every open row in a category to count issues and identify the
  highest severity before limiting citations. With no open rows, a pass requires a
  current, successful producer receipt for that database and category. A snapshot,
  a configured price or a different successful check cannot establish coverage.
  Missing, disabled, stale, partial and failed checks remain unknown. The analyzer cycle
  writes receipts for its rules, the advisor and the forecaster. The migration DDL poll
  (`migration.enabled` and `migration.activity_polling`) attests `migration_safety` while
  its polls succeed; with either off the check is unknown as disabled. The daily upgrade
  readiness run attests `upgrade_readiness` until its next run is due. A producer that
  reports no coverage (cloud telemetry, cost) reads "has not reported coverage".
- **Schema lint**: a live, read-only scan of the lint rules (when `schema_lint.enabled`); a
  rule in `schema_lint.disabled_rules` or whose catalog read failed is unknown.
- **Restore drill**: a pass in the last 35 days passes; an older pass warns, or fails when
  the newest drill failed; drills that never passed fail; no drill yet is unknown.
- **Settings**: one read-only probe of `pg_settings` under a 5 s `statement_timeout`.

What a SQL-only connection can grade: Schema, Workload, Configuration, Security and Lifecycle
in full. Recoverability is `unknown` until a restore drill has run, and on a managed platform
without cloud telemetry. Capacity and cost needs the forecaster's history. Right-sizing
needs `cost.rates`, and even then it warns on an open right-sizing finding and is otherwise
unknown: no producer attests right-sizing coverage, so it cannot pass.

## The delta

Each grade is compared with the previous graded run. The delta lists the dimensions whose
letter, coverage band (`low` below 60%, `partial` below 90%, `high`) or check results
changed, with the checks that moved. An unchanged run has an empty delta: silence means
healthy. The first run's delta is the whole report (`first_run`). A rubric change bumps the
version; the delta then says `rubric_changed` and lists the new report instead of comparing
letters across versions.

## Runs

`sage.review_run` holds one row per run: `kind` (`grade`, or `review` for a Sage Review),
`triggers` (`first_look`, `daily`, or the trigger kinds of a review, see [Triggers](#triggers)), `rubric_version`, `status`, `overall_grade`,
`overall_score`, `coverage_pct`, `started_at`, `finished_at` and `error`. A run is `running`
until it ends `done`, `partial` (a producer could not be read: its checks are unknown and the
error names it) or `failed`; a finished run never moves again. One run per database can be
running (a partial unique index); a second gets "already running". A run a killed sidecar
left running for 30 minutes is failed with "sidecar stopped during run". `sage.review_grade`
holds each dimension's letter, score, coverage and check results. Runs are kept 400 days.

## The Review page

`#/review` (Operate, every role) shows one database's review: the database named in `?db=`,
else the one picked in the header. The grade chip on the first look ("Day-one grade") and in
the database page header ("Grade") links to `#/review?db=<name>`. Neither chip shows before
the first grade.

What the page shows, top to bottom:

- **A running banner** while a grade is in progress ("A grade is running since ..."). The
  page then polls every 5 seconds, and the poll after the run ends swaps the banner for the
  new grade. Before the first grade it says "First grade runs after the first look."
- **The grade card**: the overall letter in large type, the coverage and the rubric version,
  and "Partial" when a producer could not be read.
- **The dimensions**: eight stacked rows (they fit a 375 px phone with no sideways scroll),
  each with its letter, its coverage and a disclosure listing the checks behind it, each
  check with its status and reason. A reason longer than 100 characters is cut, with the
  full text on hover.
- **What changed since <date>**: the checks that moved since the previous grade, as
  `check: Fail → Pass`, or "No change since <date>". A first grade says there is nothing to
  compare with, and a rubric change is named.
- **The report** shows the model pass status and ranked findings. For a grade alone
  it lists failed checks followed by warnings, with critical checks first. A Deep Review
  shows the investigation's own run ID, evidence and recommendations. Its grade can
  precede the latest grade. Use **Investigation link** to return to that run. If the
  pilot created a pending change, **View plan** opens the existing plan controls.
- **The review scorecard** (review-05b): the model gate card and the scorecard by origin. It
  is read on its own, so a scorecard that cannot be read is named in its section with Retry
  and the rest of the page stays; see
  [On the Review and Value pages](#on-the-review-and-value-pages).

Letters are written out on a colour with at least 4.5:1 contrast, so colour is never the
only signal. A dimension or overall without a letter reads "Unknown: <reason>" (for example
"Unknown: coverage 42%, below 60%" or "Unknown: 3 of 8 dimensions known, 4 needed"), never a
grey letter or an empty cell. A letter outside A to F or a score outside 0 to 100 reads
"Unknown: invalid grade". Model text is shown as plain text, never as HTML or markdown.

## Read receipts

Opening a finished review (`done` or `partial`) sends
`POST /api/v1/databases/{db}/review/runs/{id}/viewed` once, unless the grade route's
`viewed_at` says this person already opened it. A failed receipt is retried once after a
second and never blocks the page. The server keeps the first `viewed_at` per run and user in
`sage.review_view` (`run_id`, `user_id`, `viewed_at`; primary key `(run_id, user_id)`), so two
tabs give one row. Receipts go with their run (`ON DELETE CASCADE`).

This is the evidence that a person read a review. The share of finished reviews opened by a
person within 7 days, per database:

```sql
SELECT r.database_name,
       count(*) FILTER (WHERE EXISTS (
           SELECT 1 FROM sage.review_view v
           WHERE v.run_id = r.id AND v.viewed_at < r.finished_at + interval '7 days'))
         ::float8 / count(*) AS opened_within_7_days
FROM sage.review_run r
WHERE r.status IN ('done', 'partial') AND r.finished_at < now() - interval '7 days'
GROUP BY r.database_name;
```
## Triggers

A review is worth most when someone has a decision to make, so events start one and the
calendar is the fallback (`internal/review/trigger`). Each trigger is a row of
`sage.review_trigger` in the database's own sage schema: `kind`, `detail` (a JSON object: the
"why now"), `fired_at`, `state`, the `run_id` that consumed it and `coalesced_into`.

| Kind | Fires when | Source |
|---|---|---|
| `enrollment` | The rollups hold two complete weekly cycles: the oldest coverage hour is 14 days old and at least 80% of the last 336 hours have a `sage.query_rollup_coverage` row. Once, and only before the first full review. The grade itself runs on day one. | polled hourly |
| `pre_upgrade` | An upgrade readiness check (`GET /api/v1/upgrade-readiness`) succeeds; once per target major and UTC day. Bypasses the interval: the review starts at the next tick. | the route |
| `unresolved_regression` | A `query_regression` or `plan_regression` finding open for 72 hours or more whose action was reverted, or that has no verified action (one that ran and that verification judged `improved` in `sage.action_outcome`). Once per finding. | polled hourly |
| `cost_growth_anomaly` | The newest whole day's database size growth (system snapshots, one value a day, 29 days) is a robust z of 4 or more over the earlier days (`baseline.Judge`, at least 7 days of history) and at least 256 MiB over their median. A missing day breaks the series. Attributed cost is not judged yet. | polled hourly |
| `large_migration` | A live migration lint (`POST /api/v1/migrations/lint`, not `static`) measured a table larger than `review.large_table_bytes`; once per table set and UTC day. | the route |
| `instance_change` | The instance class, vCPU count or memory that cloud telemetry reports differs from the last value seen (`sage.review_trigger_state`). A fact unknown on either side is not a change; the first observation is recorded, not fired. Without a cloud adapter (self-managed, Neon, Supabase, serverless) this kind is unavailable: pg_sage does not guess. | polled hourly |
| `calendar` | Calendar interval for the active mode, measured from the last review. | hourly |
| `fleet_outlier` | The fleet triage picked the database for a deep review ([fleet tiering](#fleet-tiering)); once per calendar month (key `fleet:YYYY-MM`). | the fleet pass |

**Coalescing.** The oldest waiting trigger opens a window of `review.min_interval_hours`
(default 24). Every trigger fired inside it joins one review run, and the run starts when the
window closes: two triggers 23 h 59 min apart give one run, 24 h apart give two. A
`pre_upgrade` starts the run at once with everything waiting. A trigger fired while a review
runs waits for the next run. The run's `triggers` lists the distinct kinds; the first trigger
is `consumed` and the rest `coalesced` into it, each with the run's id.

**Leader, restart and claims.** The loop ticks every 5 minutes, on the leader only. It claims
the due triggers with `FOR UPDATE SKIP LOCKED` (two sidecars never claim one trigger), records
the run id on the claim as soon as the run is recorded, and holds the claim for 35 minutes (the
stale-run reaper's 30 minutes, plus margin). A claim whose sidecar died goes back to `fired`
when its lease ends, keeping its run id: the next leader consumes it into that run if the run
finished, waits while it runs, and starts a new run if it failed or has been running for
longer than the lease (its sidecar died mid-run; the new run's reaper fails it). So a trigger
gets one finished run. A grade that is already running makes the loop release the claim and
retry at the next tick.

**What a run does.** A trigger starts a graded `review` run. With Deep Review enabled,
the scheduler also records an investigation or an explicit reason it cannot start one.
A grade may finish while its investigation is still waiting for evidence. Inspect the
`why_now` list on the relevant record. The calendar uses `review.calendar_days` (30 days)
for ordinary reviews and `review.deep_review.schedule_days` (7 days) for the preview.
Eligible events may trigger an earlier review.

**Errors.** A failed trigger insert names the kind and the database and is returned to the
source. The routes log it and answer as before; it is counted in
`pg_sage_review_trigger_fire_errors_total{kind}`. `pg_sage_review_runs_total{cause}` counts
the runs started by an `event` or by the `calendar`. The median time from trigger to finished
run is `SELECT percentile_cont(0.5) WITHIN GROUP (ORDER BY r.finished_at - t.fired_at) FROM
sage.review_trigger t JOIN sage.review_run r ON r.id = t.run_id`.

## Fleet tiering

A full agentic review of every member of a large fleet costs more than the databases do: an
estimated $3,000 to $18,000 a month for 1,000 small agent-created databases, against $100 to
$300 for a tiered pass. In fleet and meta mode, with `review.enabled`, the leader runs one
tiered pass of the fleet a calendar month (UTC) on the control database
(`internal/review/fleet`). Single-database installs never run it.

1. **Rollup**, deterministic, for every member, read-only from its own sage schema: the newest
   grade and the one before it, coverage, the newest run's candidates by generator and their
   best deterministic score, the idle rule (no workload calls for 14 days, pg_sage's own
   excluded), the database size and, only with operator rates in `cost.rates`, its monthly
   cost. Eight members are read at a time.
2. **Triage**, a low-cost model over the rollup (`review.triage_model`, default the general
   client's model), 200 members a call, each call's prompt under about 50K tokens, purpose
   `review_triage`. The model names outliers by rollup id (`R1`..) and cites the rollup ids its
   reason rests on. An item naming an unknown member, citing an unknown id, citing nothing or
   naming a member twice is dropped with its reason. A batch whose call fails (the error class
   is stored: `timeout`, `rate`, ...), whose reply is empty, or whose reply is not JSON
   (markdown fences are fine) is triaged deterministically instead: a grade drop of 5 points or
   more, an F, a candidate scoring 10 or more, or a cost of 3 times the fleet median, ranked in
   that order. With llm disabled the whole triage is deterministic.
3. **Fleet review**, once over the rollup, its answers computed in code: the abandoned members
   (the idle rule), the anti-patterns shared by two or more members with the same candidate
   kind (`generator/kind`) and the same schema fingerprint (fleet learning's table shapes),
   and what retiring the idle members would save a month (only priced members carry dollars;
   the rest are counted as unpriced). The general client writes a short summary over those
   facts (purpose `review_fleet`); without it the summary is a template. A fleet of one skips
   this tier and the model triage.
4. **Deep reviews** only for the top outliers, at most `review.fleet_deep_max` (default 30) a
   calendar month; members waiting from an earlier month go first, then by need. The month's
   tokens (200,000 a review on average) are split by need with `fleet.AllocateByNeed` (each
   between half and three times the even share). A deep review is a `fleet_outlier` trigger in
   the member's own queue, with its tokens in `detail`; the member's trigger loop runs it. The
   31st outlier waits for the next month. A member gets one fleet deep review a month.

Each member moves `rollup` -> `triaged` -> `deep_scheduled` -> `reviewed` in
`sage.review_fleet_member`; `reviewed` comes when a run consumed its trigger. A fleet-wide
emergency stop halts scheduling: the outliers stay `triaged` and are scheduled at the next
hourly tick after the release. The pass row (`sage.review_fleet_pass`) keeps the triage mode,
its reasons and error class, the fleet review and the per-tier tokens and cost (`tier_tokens`,
priced from `llm.pricing`); `sage.llm_usage` attributes the tiers' spend by purpose
(`review_triage`, `review_fleet`, `review`). Nothing here changes a monitored database.

## Candidates

Generators turn workload evidence into suggestions. The action types, approval
requirements and recovery procedures below describe the candidate contracts.
Deep Review records all generator and model suggestions as advice. Only the
[separate query regression pilot](deep-review.md#operator-decision) can submit
a pending plan. It cannot approve that plan.

Each candidate (`internal/review/candidate`) has:

- an `id`: the SHA-256 of its generator, kind, target and forward SQL, so the same proposal
  keeps its id across reviews;
- an `action_type`: a registered executor contract, or `advice` (text for a person) or
  `operator` (a step an operator runs);
- the forward and rollback SQL, rendered by the existing builders (never free text);
- `evidence_ids`: the pack facts it rests on, each of which must resolve in the pack;
- a `prediction`: metric, direction, size, the lab ladder tier that measured it (`none` when
  nothing did), its source, and the computed quantities;
- `approval`: `automatic` or `approval_required`.

Validation refuses an unknown action type, a candidate without evidence, an evidence id the
pack does not hold, a registered action without SQL, and SQL that classifies as another action
type. A step that is never automatic (table rewrites, type changes, dropped data, restarts,
topology, privilege revokes, pooler mode) is forced to `approval_required`.

Candidates are stored in `sage.review_candidate`, one row per (run, candidate), and go with
their run. A candidate starts `proposed` and moves once: to `planned`, `rejected` or
`superseded`. A superseded candidate never becomes planned.

The window is `review.window_days` (default 90, 14-100). When the retained history is shorter,
the pack is shorter and the generator reports its coverage as `partial`.

## Index portfolio generator

The `indexes` generator screens for duplicate, overlapping and locally unused indexes.
Treat each suggestion as advisory. Deep Review cannot retire an existing index.

- For exact duplicates, the generator prefers a constraint backing index, a unique
  index, then the most scanned index, with ties broken by name.
- For consolidation it considers leading keys of a wider B-tree index on the same
  table. The scheduled preview does not invoke HypoPG to measure a consolidation.
  Check the effect on query plans and workloads separately.
- For nonuse, check the observed interval and continuity of the object's identity,
  scan counters and reset epoch. Missing samples or a new incarnation can make
  eligibility unknown. Check replica use and rare workload cycles independently.

The generator protects primary, unique, invalid, constraint backing and partition
indexes. It also protects indexes that another suggestion relies on. A positive
`optimizer.max_indexes_per_table` caps candidates per table. The unused-index
generator requires a window of at least 14 days.

Reported index bytes describe the object size. Estimated write savings use inserts
and updates as an upper bound. A HOT update writes no new index entry.

## Schema debt generator

The `schemadebt` generator joins the shapes the schema lint finds to a rate. The lint says
"int4 key"; the runway monitor says "sequence at 80%"; this generator says "exhausts in 247
days" and attaches the migration plan. It reads the pack's schema, workload and index sections,
the catalog facts of the debt columns (bounded, read-only), and the sequences' samples in
`sage.runway_samples` since the pack window's start (the newest epoch of each sequence only).

| Kind | When | Output |
|---|---|---|
| `int4_key` | A single-column `smallint` or `integer` primary key fed by a sequence (serial or identity). | Under 365 days of measured runway: `prepare_sequence_capacity_migration` with the sequence playbook's forward-fix script. Otherwise `advice`. |
| `fk_type_mismatch` | An integer foreign key column narrower than the key it references. | `advice`: the referenced key's sequence rate against the column's own limit. |
| `timestamp_without_time_zone` | A `timestamp without time zone` column of a table the window's top query families read. | `advice` carrying the online swap to `timestamptz`, or `advice` saying why it cannot be planned. |
| `large_unpartitioned_table` | An unpartitioned table of at least `review.large_table_bytes` (default 10 GiB) whose primary key or an index leads with a date or timestamp column. | `advice`: range partitioning on that column. |
| `queue_table`, `soft_delete_table` | At least 100000 rows updated or deleted over the window, at least half of all its writes, and a `status`/`state` or `deleted_at`/`is_deleted`/`deleted` column. | `advice`. |
| `column_swap` | Beside an int4 key or a foreign key mismatch, when the migration planner drafts the online widening. | `advice` carrying the planner's expand, backfill and contract script for a person to run. An `operator` step needs a setting landing pg_sage can watch, and a column type is not one. |

**The runway arithmetic.** The rate is a least-squares fit of the sequence's samples against
time, in values a day. The remaining values run from the newest sample to the binding limit:
the smaller of the sequence's own limit (as the runway store records it) and the column's type
(2147483647 for `integer`; the minimum, -2147483648, for a descending sequence, which the store
samples negated). The runway is the whole days of remaining values at that rate, and the
statement gives the range at the rate plus and minus 2 standard errors. With fewer than 3
samples, or samples all at one instant, the statement is `rate not measured yet` and no date
is given. A rate at or below zero is "not consuming values", also without a date.

**Never automatic.** Every schema-debt candidate needs a person's approval at every trust
level: the capacity migration's contract is forward-fix only and direct execution is disabled;
a type change, a table rewrite and a partition conversion are never automatic. When the planner
refuses a column (an identity column, a default that is not the column's own sequence, a
partitioned table, foreign keys it cannot carry over), the refusal is attached to the debt
item's reason and the runway is kept.

The review's numbers are the debt items with a measured runway, and the share of int4 keys
whose runway is measured rather than `rate not measured yet`.

## Configuration generator

The `config` generator judges the server's settings as a set. Every setting of the pack whose
source is not the built-in default is listed as a fact. Then a fixed rule table checks each
judged setting, default or not, against the workload and hardware facts that contradict it:

| Setting | Judged against | Rule |
|---|---|---|
| shared_buffers | the server's memory | Under 15% or over 40% of memory (from the provider's memory fact) proposes 25%. |
| work_mem | the temp files written per hour | 256MiB or more of temp files an hour doubles work_mem, capped at 25% of memory shared by `max_connections`. |
| max_wal_size | requested against timed checkpoints and the WAL rate | More requested than timed checkpoints sizes max_wal_size to one `checkpoint_timeout` of WAL times (1 + `checkpoint_completion_target`), rounded up to a whole GB. |
| random_page_cost | the storage class | 2 or more on a managed service (SSD storage) proposes 1.1. A self-managed server's storage is not known, so it is not judged. |
| effective_io_concurrency, io_method | PostgreSQL 18's asynchronous I/O | On 18, an `effective_io_concurrency` of 1 or less set outside the defaults becomes 18's default 16; `io_method = sync` is advice. |
| idle_in_transaction_session_timeout | sessions idle in a transaction | Off while sessions sit idle in a transaction is advice for 30min, set per database with approval. |

Values are computed in code and clamped to the `pgconf` safe range; a value outside it is never
emitted. How a contradiction becomes a candidate:

- A reloadable setting on a self-managed server is an `alter_system_guc` step that needs
  approval. Its rollback restores the value the pack saw; the executor captures the live prior
  again when the step runs.
- A restart-bound setting (`pgconf.RequiresRestart`) on a self-managed server is an
  **operator** step: the operator runs `ALTER SYSTEM` and restarts, and pg_sage watches the
  setting land. At most one restart-bound step is proposed per review; another goes to the next
  review.
- On a managed service every setting is an operator step carrying managedparam's proposal (the
  provider command and its revert). pg_sage never applies or reverts it.
- Where managedparam cannot describe the change (Neon, Supabase, Lakebase, an unknown platform),
  the candidate is advice, with the reason.

Every configuration prediction says it has no control group: a global setting is verified as an
interrupted time series against the seasonal baseline. The review's number is the count of
settings the workload contradicts. The LLM configuration advisor keeps running as before.

## Autovacuum generator

The `autovacuum` generator sizes each table's own autovacuum settings from its vacuum history in
the pack: its live rows, its dead tuples on each day of the window, and the server's autovacuum
settings (PostgreSQL's defaults when the pack has none).

1. The target is a dead-tuple peak of at most 5% of the live rows. A table whose peak is at or
   under the target gets nothing.
2. After the last missing day, take the median positive daily rise in estimated dead
   tuples and divide by 24. A decline cannot identify its cause. No positive rise
   means there is no growth forecast.
3. Subtract estimated growth during `autovacuum_naptime` plus one hour from the target.
4. The threshold keeps its value unless it is over a tenth of the budget. The scale factor takes
   the rest of the budget (at least 0.001), and the analyze scale factor half of it.
5. The step is `ALTER TABLE ... SET (...)` (`set_table_autovacuum`). Its rollback is `RESET` of
   the keys the table had no value for, or `SET` of their prior values. One statement must roll
   back exactly, so a key whose prior state differs from the scale factor's is left out.

The separate vacuum debt signal requires three consecutive days for the same table.
Two successive rises warrant investigation. Check for batch writes, worker capacity
and long transactions before changing settings. All preview tuning remains advisory.

The generator skips a table with fewer than two consecutive recent measurements,
unknown live rows, disabled autovacuum or unreadable storage settings. It also skips
tables below 100,000 rows. When the available settings cannot meet the target,
the generator can flag a risk that autovacuum is falling behind.

## Connection generator

The `connections` generator judges the connection architecture from the window's
`workload_sessions` snapshots: the newest 288 for recycle herds, and the whole window for each
role's cluster-wide peak, each role's longest idle-in-transaction session and each
application's state mix. It reads `pg_sage`'s history and, on the monitored database, the
roles it names (bounded, read-only). Its candidates cite the pack's connection hours and the
`max_connections` setting.

| Kind | When | Output |
|---|---|---|
| `recycle_herd` | In at least 3 samples, more than 30% of an application's sessions (10 or more) connected in the same minute. | `advice`: jitter the pool's connection lifetime, so its sessions stop reconnecting together. |
| `pooler_sizing` | An application with 10 or more sessions on average, at least half of them idle. | `advice`: a pooler in transaction mode with a pool of its active peak plus 20%, and what transaction mode breaks. |
| `idle_in_transaction_timeout` | A role's session sat idle in a transaction for more than 10 minutes, and the role's own timeout is unset or looser. | `set_role_timeout`: `idle_in_transaction_session_timeout = '600000ms'` for the role in this database. Its rollback restores the role's prior value, or resets it. |
| `role_connection_limit` | Under 10% of usable connections (`max_connections` less the reserved slots) were free at the window's peak, and the role's peak is over its fair share (the usable connections over the roles seen). | `set_role_connection_limit`: the role's peak plus 20%, capped at the usable connections, and never below the peak plus the contract's margin (2 sessions or 10%). Its rollback restores the prior limit. |

A session whose `backend_start` pg_sage's role cannot see has no age and is skipped. A
negative age (clock skew, or a session that connected during the read) is skipped too. The
coverage counts both. A truncated age read is judged against the application's session
total, so a cut list never inflates a share.

Role changes need human approval under their own contracts. The generator excludes
protected roles and reports a reason. Its suggestions stay advisory. Pooler changes
remain the operator's responsibility. Check the reported headroom against the peak,
the application's workload cycle and the number of sessions PostgreSQL could observe.

## Plan-stability generator

The `planstability` generator looks for the statistical cliffs a plan can fall off before it
does: a column the planner's sample describes badly that a top query filters on. It reads the
pack's top 20 queries by total time, their statement texts (filters are read from the
normalized text: `col = $1`, `$1 = col`, `col IS NOT NULL`, `col < $1`; a text that does not lex
is skipped with the reason) and, from the monitored database through the bounded read-only
reader, `pg_stats` (null fraction, distinct values, correlation and the leading
`most_common_freqs` value: a frequency, never a value), `pg_attribute.attstattarget`,
`pg_class.reltuples` and `n_mod_since_analyze`. No user data is read.

A [`plan_flip_after_analyze`](findings.md#plan_flip_after_analyze) finding whose one
re-ANALYZE did not restore the earlier plan is reopened with `reanalyze_verdict: no_change` and
`handed_to: plan_stability` and no SQL: pg_sage never runs a second automatic ANALYZE of that
relation within 24 hours. The per-column statistics target this generator proposes for the
query's filtered columns is the next step for it.

| Cliff | Flagged when | Proposal |
|---|---|---|
| Tiny non-null share | `null_frac` >= 0.999 on a column filtered with `=` or `IS NOT NULL` | `set_column_statistics`, then `analyze_table` |
| Skew beyond the sample | leading `most_common_freqs` > 0.5 with more than 1000 distinct values | `set_column_statistics`, then `analyze_table` |
| Time-ordered inserts past the histogram | `correlation` > 0.95, more than 10% of `reltuples` changed since the last ANALYZE, and more distinct values than the column's target (fewer means every value is in the most-common list and there is no histogram) | `set_column_statistics`, then `analyze_table` |
| Correlated predicates | two or more equality columns of one table whose stored plan's scan estimate is off from its actual rows by more than 10x | `create_statistics` (`dependencies`, `mcv`), pg_sage's form |

The suggested target is ten times the effective current value, capped at 10000.
An operator can compare estimates on a separately approved, isolated clone. The
preview cannot submit these statistics changes or run production `ANALYZE`. Restoring
a previous target, including the inherited default, cannot restore replaced planner
samples or guarantee the old plan. See [clone comparisons](deep-review.md#clone-comparison).

Without an executed plan (no `auto_explain`, as on Neon and Lakebase) the correlated-predicate
rule compares the stored estimate with the rows each call returned (estimate drift only) and
says so; without a captured plan it is not checked, and the coverage says which query.

A table whose statistics pg_sage cannot read is `unknown`, never "no risk": the coverage is
partial with `pg_stats:<table>` missing and a note with the reason, which is the exact
`GRANT SELECT ON TABLE ... TO <role>` when the role cannot read it, "never analyzed" when the
table has no statistics yet, or "not found". A filtered column with no `pg_stats` row of its
own (a partitioned table keeps only inherited statistics, or the column was added since the last
ANALYZE) is noted as unknown the same way.

## Capacity generator

The scheduled `capacity` generator reads database and table sizes from the pack
and call counts from daily rollups. It produces advice.

- Size series need at least seven daily points. A least-squares fit projects size
  at 30, 90 and 365 days, with a band of twice the prediction's standard error.
  Missing days retain their places in the series.
- An idle database needs at least 14 consecutive observed days without workload calls.
  A gap ends the quiet period. An uncaptured statement counts as workload.

The scheduled preview does not attach a cloud sizing adapter, rate source or forecast
log to this generator. Use the dedicated cloud telemetry and cost views to check
storage headroom, instance sizing and pricing.

## Model pass

In the Deep Review preview, `review.model_pass: auto` allows a usable model to rank
candidates, challenge them, link related issues and suggest hypotheses. With discovery
enabled, a model may also investigate an empty candidate list. The model cannot approve
a step or submit SQL for execution. The optional index pilot makes its decision
separately from the ranking.

**What a provider receives.** A request can include the database name, model-tier
pack facts, candidate metadata, predictions, evidence references, grade scores and
letters. The candidate's operation SQL and generator prose stay local.
Discovery also allows bounded history and diagnostic results to enter the conversation.
Turning off discovery still permits a ranking pass on available candidates. To disable
this model pass, set
`review.model_pass: "off"` and restart. Other provider clients, including fleet triage,
have separate controls.

| Evidence | Example of what the model sees |
|---|---|
| A pack fact, cited as `E5` | `index/idx/public.orders_created_at {"size_bytes":8192,"scans":0,...}` |
| A candidate, cited as `E1` | `{"candidate_id":"E1","kind":"unused","target":"public.orders_created_at","prediction":{"metric":"index_bytes","tier":"none"},...}` |
| The grade | `dimension indexes: grade C, score 60, coverage 100` |
| A pack section, on request | Normalized statements with literals redacted, as untrusted data |
| History, on request | Aggregate counts and execution times over completed UTC hours |
| Diagnostic, on request | Lock waits, vacuum activity, local scan totals or a query comparison |

The [model tier](security.md#workload-evidence-pack-tiers) excludes most-common
values, histogram bounds, plan filter values and literals. With
`review.hash_identifiers: true`, the model sees keyed pseudonyms for schema, table,
index and column names, plan CTE and function names, and the family ids and plan
fingerprints derived from names. User-defined column types show as pseudonyms or `?`.
The operator report maps recognized pseudonyms back to names.
The provider sees aliases for candidate targets naming applications, roles and
cloud instances regardless of the catalog hashing setting. It names each candidate
by its alias (`E1`), never by its internal ID, which is a hash of the target.
When hashing is on, SQL names missing from the catalog can appear as `?`.
A build without the PostgreSQL scanner omits the SQL and shows known aliases only.
The configured database label is still visible to the provider. Check
[provider routing and retention](security.md#sage-review-model-pass-and-provider-retention)
before enabling the model pass.

**Which model.** The runtime selects the dedicated `llm.review_llm` client, otherwise
the optimizer client, then the general client. A separate setting,
`llm.review_llm.fallback_to_general` (default true), permits switching from an unavailable
client to a usable general client before reserving the pass. Review every eligible
endpoint before opting in. A spent budget or open breaker can skip the pass even with
`review.model_pass: "on"`. Each call has an output cap of 6,000 tokens or a lower
configured `llm.review_llm.max_output_tokens` or remaining sample allowance.

**Variance control.** One shot is not a review: `review.model_runs` (default 3, odd, 1-5)
independent runs are combined in code.

- `majority` (default): a candidate is kept when most runs keep it, at its median rank (ties:
  more votes, then the deterministic score). A hypothesis survives when most runs propose the
  same `(kind, target)`, case and spaces aside; a link when most runs give the same pair and
  relation. Report text comes from the first run that wrote a cited one.
- `refute`: run 1 ranks; run 2 sees run 1's kept items and must refute each with cited
  evidence. A refutation whose claims survive the filter drops the item. Only these two runs
  are made, and run 2 is skipped when run 1 keeps nothing.
- `model_runs: 1` applies no consensus; the report says `single run`.

When fewer than a majority of the runs finish, the model's output is not used.

**Claims and citations.** A run assigns short aliases such as `E5` to candidates,
individual model-tier facts and tool results. If the initial evidence would exceed the
run budget, Review prioritizes candidate facts and identifies the subset. The model
can request more evidence within its limits. Unknown aliases are rejected. For
operators, resolved evidence paths and object names map back to the local catalog.

The model should keep prose qualitative. A measurement needs a supported form,
such as `public.orders_idx had 0 scans`, with the exact index, value and unit from
the cited observation. Predicting a saving or citing another index cannot establish
that measurement. A matching qualified object name may contain digits. A claim that
a counter rose from zero requires matching adjacent hourly observations without a
reset. A citation alone cannot prove a cause or exclude every competing explanation.

Read the three counts separately.

- `dropped_claims` includes filtered supporting claims and prose such as a title,
  criticism or report text. It can include accurate observations in unsupported forms.
- A link, hypothesis or report can be rejected after losing its support. Some rejected
  entries therefore overlap with filtered fragments. A ranking may survive without
  supporting prose. Invalid candidates, duplicate entries, unknown decisions and invalid ranks
  are rejected. The model may copy a candidate's issued alias in a ranking or
  link. A shortened candidate hash is never completed by guessing.
- A dropped candidate is a separate decision. For example, requesting more evidence
  can withhold an index change even when every supporting claim passes. The
  model is asked for a positive rank on every decision. If it sends zero or omits
  the rank with `needs_evidence`, Review treats that as an unranked abstention.
  This cannot contribute a keep vote. For a withheld candidate the report includes
  the first cited request's supporting claims unless a refutation takes precedence.
  In Deep Review, find **Issues outside the model ranking**. Expand **Advisory
  model observations** under an issue to see those claims and their individual
  evidence IDs. The reason stays visible when collapsed. Older reports without
  saved claims have no disclosure.

A rate-limited run stops with error class `rate`. With automatic effort on
`gemini-4-carbon` at Google's direct OpenAI-compatible endpoint, capped Review tool
calls use low reasoning effort from the first turn. Explicit choices take precedence.
If the provider reports `finish_reason=length` without a final submission, inspect
output and reasoning budgets. Compare completed submissions, withheld candidates
and citations on the same synthetic observations. The deadline and cumulative token
limit still apply.

**Without a usable model**, a skipped or failed pass can leave a deterministic
ranking and templated report. The score uses predicted effect, confidence and risk.
Read the reason alongside the status. A failed key lookup, exhausted investigation
budget or failed receipt write can stop the episode before the report is saved.
A completed grade can still be available. Configuration changes require a restart.
A changed model or policy can make pending work inconclusive.

**Stored runs.** Every model run is one row of `sage.review_model_run`, written once with its
final status (`done`, `failed`, `skipped`): `attempt`, `role` (`rank` or `refute`), `model`,
`prompt_version`, `pack_hash`, the raw output (capped at 256 KiB, `raw_truncated` set when
cut), `output_sha256` of the whole output, `kept_claims`, `dropped_claims`, `tokens_in`,
`tokens_out`, `cost_usd` (NULL when `llm.pricing` does not price the model), `error_class`
(`rate`, `timeout`, ...) and `reason`. The table is append-only: a trigger refuses every
UPDATE. A plan's audit record cites `output_sha256`, so a plan can be replayed against a later
model. Rows go with their review run.

## From review to plan

The [Deep Review preview](deep-review.md#operator-decision) has two distinct outputs.

1. **Advisory report.** The plan compiler considers ranked candidates and hypotheses.
   It validates typed templates against the local evidence pack and checks conflicts,
   ordering and measurement requirements. A missing prerequisite can defer a dependent.
   The coordinator converts every remaining step to advice and stores the report with
   `sage.review_plan` and `sage.review_advice`. A high ranking, a model vote or a
   prediction cannot submit a change.
2. **Optional pilot.** With discovery and `proposals_enabled` both on, a concluded
   investigation with a complete grade can prepare one pending index plan. It requires
   a measured query regression and a matching validated recommendation. Inspect the
   exact target, preconditions, measurement plan and recovery limits. Approve or reject
   the plan through the [ordinary plan controls](policy-gate.md#plan-approval-coverage).
   The executor must recheck authority and evidence before acting. The measured verdict
   is separate from approval. The pilot never authorizes an index retirement or
   production statistics refresh.

Existing plans remain subject to their own approvals and policy. For a model-origin plan,
a model action generally requires a separate step approval. Missing provenance also
requires one. Only a matching, current G-M1 grant can remove that extra requirement
where the action's own policy permits it. The pilot always requires a human decision.

## Scorecard and the model gate

The scorecard counts proposed plan steps and their outcomes by origin (`generator`,
`model`, `person`) and by generator name. Advisory review activity can appear in
the scorecard. The authority gate excludes Deep Review investigations.

| Count | Meaning |
|---|---|
| `proposed` | every action or operator step of the review's plan |
| `accepted` | the step has its own live approval, or it was started (a person approved it) |
| `verified_improved`, `no_change`, `regressed` | the verifier's verdict |
| `inconclusive` | an inconclusive or expired verdict |
| `unverifiable` | the verifier could not measure it |
| `reverted` | any rollback of the step: its state, or its action's `rolling_back`, `rolled_back`, `rollback_failed` or `reverted` outcome |
| `pending` | no verdict yet |
| `decided` | improved, no change or regressed, plus every reverted step |

`model_only_accepted` counts accepted model steps that no generator of the same review also
proposed (same action and SQL). The reads are SQL over `sage.review_run`,
`sage.review_model_run`, `sage.review_plan`, `sage.plan_step`, `sage.plan_step_origin`,
`sage.plan_step_approval` and `sage.action_log`; the arithmetic is in Go. Read it with
`GET /api/v1/databases/{db}/review/scorecard` ([API](api.md#sage-review-scorecard)) or the MCP
tool `review_scorecard`.

**Which reviews count.** The gate considers recent completed reviews of this database
with a successful pass by the current model only. It excludes Deep Review investigations,
configured fixtures and databases identified as clones. A different model identifier
starts with no qualifying evidence. Treat changes behind an alias as requiring a fresh
evaluation. The identifier cannot detect them.

**G-M1 evaluates eligibility for a scoped grant.** The required window is at least
`review.gate.min_reviews` (default 50). With a smaller configured minimum, G-M1 can use
up to 50 available reviews to improve precision. It counts each review once per origin.
Any rollback counts against that origin. An improvement requires every decided step
from the origin to have improved.

- Both origins need decided outcomes across the window. The 95% Wilson interval for
  each improvement rate and the model revert rate can span at most 30 percentage points.
- The model's improvement rate must be within `review.gate.max_gap_points` (default 10)
  of the generators' rate or better. Its revert rate cannot exceed
  `review.gate.max_revert_pct` (default 2%).
- The overall comparison and each action receiving authority must qualify independently.
  A passing evaluation requests an admin decision in the Inbox. Approval binds the model,
  database and qualifying actions. A grant cannot apply to a different scope.

**Revocation and expiry.** The runtime evaluates the gate after grading and on a separate
30-minute timer. A failed evaluation window or a changed model can revoke the grant.
At execution the latest G-M1 decision must match the approval and be less than one
hour old. Stale evidence cannot remove the extra step approval requirement.

**G-M2 controls automatic model use.** It examines the configured minimum number of
eligible reviews. If none contains an accepted step proposed only by the model, an
`auto` pass can skip that model. The explicit `"on"` setting overrides this skip.
Provider availability, budgets and other checks still apply.

**Stored decisions.** `sage.review_gate` retains the model, rule, tick, evaluation
time, verdict, reason, counts, intervals and any approval or revocation. Review the
recorded scope and current thresholds before acting on a promotion.

### On the Review and Value pages

The Review page shows the scorecard under the report; the Value page (`#/value`) shows a
compact section for the database picked in the header (the whole fleet has none, and says so),
with a link to the review. Both read `GET /api/v1/databases/{db}/review/scorecard` each minute.

- **The gate card** is the newest G-M1 evaluation: "Model gate: 32 of 50 reviews; model 78%
  improved vs generators 84%; reverts 0%", then its verdict (`Not eligible`, `Eligible, not
  yet filed for approval`, `Waiting for an admin's approval`, `Granted by an admin` with the
  approver, `Revoked`) and its reason, and the newest G-M2 reason. An evaluation without its counts shows its reason instead. Before the
  first evaluation it reads "Model gate: 0 of 50 reviews; not evaluated yet".
- **Approval** happens in the Inbox, like every autonomy promotion: a pending G-M1 shows an
  admin "Approve in the Inbox", and the Inbox's Approve (typed-phrase confirm, high risk)
  posts `POST /api/v1/databases/{db}/review/gate/{id}/approve`. Other roles see the verdict
  only.
- **The table by origin** (generators, model, people): proposed; accepted of proposed;
  improved and reverted of decided, each with its rate; no change, regressed and pending.
  The Value page shows proposed, improved and reverted.

Every count is shown with its denominator. A rate whose denominator is under 10 reads "too
few to judge", never a percentage. A count that cannot be one (negative, fractional, or more
than its denominator, a rate above 100%) reads "invalid", never the number. No reviews in the
window reads "No reviews yet".
