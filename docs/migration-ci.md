# Migration review in CI

pg_sage reviews a migration **before it merges**, with the same engine its migration
advisor uses on DDL that is already running. One review, three ways in:

| Entry point | Who it is for | Auth |
|---|---|---|
| `pg_sage lint-migration` | CI pipelines (GitHub Actions, any runner) | A read-only DSN in `SAGE_LINT_DATABASE_URL`, or none with `--static` |
| `POST /api/v1/migrations/lint` | CI jobs and tools that talk to the pg_sage API | A signed-in session (any role), or an API token with the `read` scope |
| MCP `lint_migration` | Coding agents | An MCP token ([MCP](mcp.md)) |

The SQL is text to analyze: **it is never run**. pg_sage reads only catalog statistics
(table size and rows, active queries and lock waiters on the table, replication lag, a
column's current type) under a 2 s `statement_timeout`.

## What a review says

Each statement gets the DDL safety rules it matches, the lock it takes, whether it
rewrites the table, the table's live rows and bytes, a safer alternative, and a
deterministic **guarded rewrite**:

* `SET lock_timeout = '5s';` before a statement that takes ACCESS EXCLUSIVE when no
  earlier statement set it (the advisor's annotation; it is advice, not a scored hazard);
* `CREATE INDEX CONCURRENTLY`, `REINDEX ... CONCURRENTLY`, `DROP INDEX CONCURRENTLY`,
  `REFRESH MATERIALIZED VIEW CONCURRENTLY`, `DETACH PARTITION ... CONCURRENTLY`;
* `ADD CONSTRAINT ... NOT VALID` followed by `VALIDATE CONSTRAINT`;
* `SET NOT NULL` through a validated `CHECK (col IS NOT NULL)`;
* `ADD COLUMN ... DEFAULT volatile()` split into a plain `ADD COLUMN`, `SET DEFAULT`,
  and a batched backfill.

A statement that holds a string literal gets no rewrite (lint redacts literals, and a
rewrite with a redacted literal would not run); apply the safe alternative by hand.

### Verdicts and exit codes

| Verdict | Exit | Meaning |
|---|---|---|
| `safe` | 0 | Every statement is known and none locks or rewrites a table |
| `review` | 1 | A rule matched (any lock or rewrite is at least review), or a statement is unrecognized or does not parse: unrecognized DDL is not proven safe |
| `risky` | 2 | A risk score of 0.7 or more, or a table of at least `migration.ddl_row_threshold` rows (default 10000) that the statement blocks for as long as the table is big: a scan or rewrite under SHARE or stronger, or an ACCESS EXCLUSIVE change with no `lock_timeout` |
| (tool error) | 3 | Unreadable, empty or over-100 kB file, no connection, a catalog read that failed or timed out |

Exit 3 stops the gate when it cannot measure the migration. The native reader uses
PostgreSQL 18 grammar and recognizes selected PostgreSQL 19 forms for review, including
`REPACK` and `ON CONFLICT DO SELECT`. An unsupported form still needs a person to review it.
The parser sees masked literals. A masked option cannot prove that a rebuild runs concurrently.

A small table can still block users. Check for long transactions before taking an exclusive
lock. A lock timeout limits how long the change waits to acquire a lock. It does not limit
how long the application waits while the change holds it. Use a separate statement timeout.
Keep related statements in their intended order. If an earlier statement moved a table or
renamed a column, verify the intended object before copying a suggested change.

### Static mode

`--static` (and `"static": true` on the endpoint) reads no database. Sizes show as
`unknown`, only the rules' intrinsic hazards are scored, and ACCESS EXCLUSIVE or a
rewrite is never below review. Give `--pg-version` for version-dependent rules (for
example a volatile `DEFAULT` on PostgreSQL 14-19); without it, a static review uses the
oldest supported major, 14, so no rule that bites on older servers is missed.

## The CLI

```text
pg_sage lint-migration --file x.sql [--static] [--pg-version 14-19]
    [--row-threshold N] [--format json|github|sarif]
```

* The DSN comes from `SAGE_LINT_DATABASE_URL` (or a file named by
  `SAGE_LINT_DATABASE_URL_FILE`). Point it at a replica or a staging copy with
  production-sized tables, as a role that can read `pg_class`, `pg_stat_activity`,
  `pg_locks` and `pg_stat_replication`; `pg_monitor` is enough. It opens one connection.
* `--format json` (default) prints the full report; `github` prints
  [workflow annotations](https://docs.github.com/actions/using-workflows/workflow-commands-for-github-actions)
  on the statement's line (risky is an error, review a warning); `sarif` prints SARIF
  2.1.0 for code scanning.
* `--row-threshold` is `migration.ddl_row_threshold` (default 10000).

### GitHub Actions

```yaml
name: Migration review
on:
  pull_request:
    paths: ["migrations/**.sql"]
permissions:
  contents: read
jobs:
  lint-migrations:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
        with:
          fetch-depth: 0 # the diff below needs the base branch
      - name: Install pg_sage
        run: |
          curl -fsSL -o pg_sage.tar.gz \
            https://github.com/jasonmassie01/pg_sage/releases/latest/download/pg_sage_linux_amd64.tar.gz
          tar -xzf pg_sage.tar.gz pg_sage
      - name: Review changed migrations
        env:
          SAGE_LINT_DATABASE_URL: ${{ secrets.STAGING_READONLY_DSN }}
          BASE_REF: ${{ github.base_ref }}
        run: |
          # A failed diff fails the step (bash -e): it never reads as "no migrations".
          files=$(git diff --name-only --diff-filter=d "origin/$BASE_REF..." -- 'migrations/*.sql')
          status=0
          for f in $files; do
            rc=0
            ./pg_sage lint-migration --file "$f" --format github || rc=$?
            # 3 is a tool error: fail. 2 is risky: fail. 1 is review: annotate only.
            if [ "$rc" -ge 2 ]; then status=1; fi
          done
          exit $status
```

The checkout needs `fetch-depth: 0`: a shallow clone has no `origin/<base>`, and a gate
that cannot list the changed files must fail rather than pass with nothing reviewed.

Without a staging DSN, drop the `env:` block and pass `--static --pg-version 17`. To
upload SARIF instead, run with `--format sarif > lint.sarif` and add
`github/codeql-action/upload-sarif` with `sarif_file: lint.sarif`.

pg_sage's own CI runs this gate against `test-fixtures/migrations` (one safe, one
review, one risky migration), statically and against its test PostgreSQL, with
`scripts/ci/lint-migration-fixtures.sh`.

## The endpoint

```http
POST /api/v1/migrations/lint
Content-Type: application/json

{"sql": "CREATE INDEX x ON app.t (c)", "database": "orders", "pg_version": 0, "static": false}
```

* Any signed-in role, or an API token with the `read` scope, may call it (it changes
  nothing). The response is the report
  (`verdict`, `max_risk_score`, `statements[]` with `hazards`, `guarded_rewrite`, `line`).
* 400: empty SQL, SQL over 100,000 bytes, a body that is not one JSON object, or an
  unsupported `pg_version`. 404: an unknown `database`. 429 with `Retry-After`: more than
  `api.migration_lint_rate_per_minute` (default 30) requests from one user, or one
  token, in a minute. 503 with the reason: no connected database, or a catalog read that
  failed or hit the 2 s timeout; never a verdict.
* In fleet mode `database` selects the instance; with one monitored database it may be
  left out. At most 4 reviews read catalogs at once, so a burst cannot take the monitored
  database's pool.

### Calling it from CI with an API token

A CI job that should use the server's own catalog view (rather than a DSN of its own)
sends an MCP API token ([MCP](mcp.md)) with the `read` scope as a Bearer header. Create
one on the **MCP tokens** page (or `POST /api/v1/mcp/tokens`) with only the `read`
scope, limited to the databases the job reviews, and store it as a CI secret:

```bash
jq -n --rawfile sql migrations/0042_add_index.sql '{sql: $sql, database: "orders"}' |
  curl -fsS -X POST "$PG_SAGE_URL/api/v1/migrations/lint" \
    -H "Authorization: Bearer $PG_SAGE_LINT_TOKEN" \
    -H "Content-Type: application/json" \
    --data-binary @-
```

* The token is the only credential such a request carries: a session cookie beside it is
  ignored, and a bad token is never retried as a session.
* 401 with `WWW-Authenticate: Bearer`: the token is malformed, unknown, expired or
  revoked. 403 `scope_missing`: the token lacks `read`. A metrics-only token is refused.
  404: a `database` outside the token's list, answered as an unknown database.
  With `api.database_grants` on, a person's token is also limited to the databases its
  owner may read now, the same 404 otherwise; if the grants cannot be checked the request
  is refused with 503 `grant_store_unavailable`.
  503 `token validation unavailable`: the control database could not check the token
  (retry; the token is not at fault). The secret is never logged.
* The rate limit counts per token (`token:<id>`), and the access log records that
  principal.
* **Databricks Apps:** the platform proxy sets its own `Authorization` header, so the
  endpoint takes the platform identity only there; from CI, use the CLI.

MCP `lint_migration` (any token with the `read` scope) runs the same review and returns
the full report under `review`. The CLI needs only a read-only DSN and no pg_sage
credential at all.

## Managed providers

The review needs only catalog reads, so it works on RDS, Aurora, Cloud SQL, AlloyDB,
Azure and Lakebase where the required catalog views are visible. The rules accept
PostgreSQL 14-19. Check each provider's available versions and permissions before using the
connected check.

## One engine

The CLI, the endpoint, MCP `lint_migration` and the migration advisor score with one
path. Name the schema and table explicitly to check column types. A connected check can
then recognize widening `varchar(20)` to `text` without a rewrite. An unqualified name or
an unreadable type leaves the rewrite warning in place. The row threshold applies everywhere.
A missing `lock_timeout` is a separate annotation.
