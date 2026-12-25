# Vector Evidence Lab

Use `pg_sage vector-lab --compare-planner` to decide whether a change to
filtered vector search is worth testing. Connect to a representative clone
with the application's role and session settings. The lab measures one
read-only, repeatable-read snapshot. It rolls back all transaction-local
settings. The report always has `"auto_apply": false`.

```bash
SAGE_VECTORLAB_DATABASE_URL=postgres://reader@clone/db \
  pg_sage vector-lab --manifest workload.json --compare-planner
```

Read `comparison.decision` first, then `reason` and `next_step`. These are
examples of decisions on sample workloads.

| Decision | Exit | Example and next step |
|---|---|---|
| `keep_current` | 0 | A small table meets recall and p95 by sequential scan. Leave it alone. |
| `try_variant` | 0 | A tenant filter repeatedly misses neighbors. Replay the named variant. |
| `inconclusive` | 2 | Three queries twice give only six pairs. Increase to eight repeats. |

Exit **1** means invalid input or a failed experiment. Only `try_variant`
names a `recommendation` in format 3. A qualified variant may still cost more
time to restore recall. Check `p95_savings_ms` and replay on a clone before
changing the application. A negative number means extra latency.

Use `"compare_planner": true` in the manifest for the same comparison.
If neither switch enables it, the original format 2 ranks variants alone.
It exits **0** and names the fastest qualifying variant, or **2** if none
qualify. That ranking alone cannot establish whether changing settings helps.

Both modes require pgvector 0.8.0 or later for iterative scans and their
limits, including on Lakebase. Errors identify an older version and name
`relaxed_order` when requested.

## What the comparison measures

1. On each trial the lab restores the connected session's planner and HNSW
   settings. It runs the ordinary filtered `LIMIT k` search first. This
   search may qualify even if PostgreSQL chooses a sequential scan.
2. It runs a separate exact `LIMIT k+1` search to score recall and ties.
3. It restores the planner settings before each variant, varies only its
   HNSW controls and runs the same `LIMIT k` search. Candidate order rotates
   across trials. An explicitly disabled index scan stays disabled.

The ordinary search and variants use the same SQL, binds, role, row-level
security and timing. Timing covers the client fetch, including reading
results. Setup and `EXPLAIN` are excluded. Common lab controls include custom
plans, a `pg_catalog` search path, 16 MB `work_mem` and explicit timeouts.
The ordinary search always runs first, so cache warmth and other application
settings can affect how well this experiment predicts production.

Format 3 reports the observed controls, p95, worst trial recall and failure
reasons under `comparison.current`. Its `queries` show plan kinds, HNSW index
names, exact counts and underfill by query. `comparison.fastest_qualified`
keeps the variant ranking separate from the decision.

### When a change earns a trial

- Supply at least three distinct query inputs and three repeats per input,
  with at least 20 paired trials overall. Distinct inputs count submitted
  float32 vectors and filter strings. Different labels alone do not count.
- Every candidate must meet the recall and latency targets, fill all
  available places up to k and show an HNSW scan in every plan. Losing
  recall on **any** paired trial rules out change advice. Already active
  settings cannot earn a recommendation.
- If current recall or fill falls short, a qualifying variant must fix at
  least two such misses after the first pass per query. Otherwise a change
  needs both a 10% and a 0.1 ms p95 gain, plus a 10% win on at least
  two-thirds of pairs after each query's first pass.
- P95 and minimum recall include first passes. Each variant's `comparison`
  explains its result with `warm_wins`, `warm_pairs`, `recovered_trials`,
  `recall_regressions`, `p95_savings_ms` and a reason. Treat these as
  workload-specific checks. Repeat with representative inputs under load.
- Empty exact results, uncertain ordinary plans, inconsistent visible rows,
  a boundary expansion at its cap or too few samples withhold advice.
  A database error aborts the experiment without publishing partial results.

## Target

- An ordinary table with a single-column, non-null, unique, valid identity key.
- `vector_column` must be a pgvector `vector` or `halfvec` column. The type is
  read from the catalog, never from the manifest, and the query vector is cast
  to that type.
- Query dimensions range from 1..2000 for `vector`, 1..4000 for `halfvec` (the HNSW
  limits). A 3072-dimension embedding therefore needs a `halfvec` column.
- Distances include `l2`, `cosine` and `inner_product` with up to 8 equality filters.
- Row-level security follows the connected role.

## Manifest fields

Save a workload like this as `workload.json`. Adapt the table, dimensions,
queries, filters and thresholds to the application. Filter strings match
`filter_columns` in order. This two-dimensional example measures 96 searches
across 24 pairs per variant. Treat the input as sensitive data.

```json
{
  "schema": "public", "table": "vectors",
  "id_column": "id", "vector_column": "embedding",
  "filter_columns": ["tenant"], "distance": "l2",
  "k": 5, "repeats": 8, "min_recall": 0.95, "max_p95_ms": 5000,
  "statement_timeout_ms": 10000, "total_timeout_ms": 120000,
  "compare_planner": true,
  "queries": [
    {"id": "a", "vector": [0.12, 0.3], "filters": ["1"]},
    {"id": "b", "vector": [13.12, 0.3], "filters": ["1"]},
    {"id": "c", "vector": [26.12, 0.3], "filters": ["1"]}
  ],
  "variants": [
    {"name": "narrow", "ef_search": 40, "iterative_scan": "strict_order"},
    {"name": "wide", "ef_search": 100, "iterative_scan": "relaxed_order",
     "max_scan_tuples": 200000}
  ]
}
```

| Field | Range | Notes |
|---|---|---|
| `k` | 1..100 | rows per query |
| `repeats` | 1..20 | measurements per query |
| `min_recall` | (0, 1] | worst per-trial recall a variant may show |
| `max_p95_ms` | (0, 60000] | client-observed p95 per variant |
| `statement_timeout_ms` | 1..30000 | also the lock timeout |
| `total_timeout_ms` | 1..600000 | whole-run deadline |
| `queries` | 3..200 | each with `id`, `vector`, `filters` |
| `variants` | 1..16 | see below |
| `compare_planner` | boolean | optional, defaults to false |

The limit is 10,000 measured searches. Comparison mode uses
`queries × repeats × (variants + 2)` including exact truth and the ordinary
search. Ranking mode uses `queries × repeats × (variants + 1)`.

### Variant settings

| Field | Range | Default | pgvector setting |
|---|---|---|---|
| `name` | unique, <=80 bytes | required | |
| `ef_search` | 1..1000 | required | `hnsw.ef_search` |
| `iterative_scan` | `off`, `strict_order`, `relaxed_order` | required | `hnsw.iterative_scan` |
| `max_scan_tuples` | 1..1000000 | 20000 | `hnsw.max_scan_tuples` |
| `scan_mem_multiplier` | 1..1000 | 1 | `hnsw.scan_mem_multiplier` |

A selective filter (say 0.5% of rows) can underfill every variant at the default
20000 scanned tuples. Raise `max_scan_tuples` for that variant. The statement
timeout still bounds the work. `scan_mem_multiplier` multiplies the 16 MB
transaction-local `work_mem` the scan may use.

`relaxed_order` may return rows slightly out of distance order. The lab re-sorts
those k rows before scoring. Rows in `off` and `strict_order` modes that arrive out of
order still abort the experiment as invalid.

## Recall and the tie rule

The exact baseline runs with index scans off and fetches k+1 rows. When the k-th
and (k+1)-th exact distances are equal, any of the tied rows is a correct k-th
answer. The lab then fetches every exact row at or nearer than the k-th distance
(at most 2k rows). Rows strictly nearer than the k-th distance belong in every
correct answer. The tied rows may fill only the places left after them. A
candidate row matches when it is a nearer row, or a tied row while tied places
remain. Recall equals `(nearer matches + min(tied matches, k - nearer rows)) / k`. A tied
row can stand in for another tied row, never for a missed nearer one. If more than
2k rows tie, the set is cut at 2k, which can only lower recall, never raise it. The boundary
query runs once per tied query and repeat under the same statement timeout and
whole-run deadline. It is excluded from the measured-query limit and exact latency.

A query with a boundary tie shows
`"ambiguous_boundary_tie": true` and the report counts tied queries in
`ambiguous_boundary_ties`. Corpora with duplicate embeddings can qualify.

## Report

`format_version` is **3** for comparisons and **2** for rankings.
Both include `vector_type`, `ambiguous_boundary_ties` when present
and, only when the manifest set them, `max_scan_tuples` and `scan_mem_multiplier`
under each variant's `settings`. `comparison.current.settings` includes the
effective values of all four HNSW controls.

Reasons a variant does not qualify include `empty_ground_truth`, `underfilled`,
`recall_below_target`, `hnsw_not_used`, `latency_above_target`.

Row IDs, vectors, filter values and connection details are never written to the
report. Query labels, variant labels and HNSW index names appear, so keep
them free of sensitive data.
