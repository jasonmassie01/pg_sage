# Can this service run PostgreSQL 19?

Start with the exact instance and major. A service can offer PostgreSQL 19 in one
region, restrict extensions in another and have a different upgrade window for an
existing database. The installation guide distinguishes supported versions from
those verified with pg_sage.
PostgreSQL 14 remains compatible but is [past community support][support].

## Check the instance

Open psql with startup files disabled (`-X`) on a disposable copy of the intended
instance. Use the same deployment settings you expect on the service. Start with a
fresh connection, outside any transaction. From the repository root run the
[read-only inventory][sql].

```psql
\i scripts/check-postgres19.sql
```

It stops on an earlier major, a development build or a failed query. On error,
disconnect before retrying. The session can have an aborted transaction and
`ON_ERROR_STOP` remains enabled. On a released 19 build, expect one JSON result
and a rollback.

- Confirm `version_num` is in the 190000 range. `read_only_probe` describes the check
  itself. A standby or a read-only default needs investigation before maintenance.
- `progress_view` and `repack_slots` describe the native rebuild facility.
  An absent view, unknown value or zero configured slots rules out proposing a
  concurrent rehearsal. The count says nothing about free slots or available disk.
- `plan_advice_setting` and `stash_advice_setting` show whether the current session
  sees each module's settings. A false value could mean the library is unloaded.
  `stash_available` describes the server package. `stash_installed` describes this
  database. Neither proves a saved hint survives a restart.
- A failure or missing value leaves that capability unknown. Keep the report
  with the instance version and date. Repeat after each service upgrade.

The check uses `SET LOCAL` for timeouts and the search path during its transaction.
It leaves data, server settings and installed extensions unchanged. A successful
read cannot qualify a provider.

Both [native rebuilds][repack] need `MAINTAIN` and spare disk space. Plain `REPACK`
holds an `ACCESS EXCLUSIVE` lock throughout. `REPACK (CONCURRENTLY)` requires a
primary key or an index-based replica identity and a replication slot. Measure
its final exclusive lock window. Transactions using an older snapshot from before
the rebuild began can see an empty table once it commits.

Confirm the provider's slot policy and the available maintenance window. Review
[plan advice][coreplan] and [saved advice][storeplan] separately. Keep changes
off until a disposable rehearsal has measured cost and recovery.

## What vendors document

Checked 29 December 2026 UTC. Every managed 19 configuration below is **not tested**
by this pg_sage qualification. Preview and extension listings may change. A blank
in provider documentation leaves the feature unknown.

| Service | PostgreSQL 19 | Native rebuild | Plan advice |
|---|---|---|---|
| [Neon][neon] | Offered | Branch walkthrough | Both modules documented |
| [Lakebase projects][lakebase] | Offered | Unknown | [Stash listed][lakebasemods] |
| [Amazon RDS][rds] | Preview | Verify slot limits | [Check packages][rdse] |
| [Amazon Aurora][aurora] | Preview | Verify on preview | Verify on preview |
| [Cloud SQL][cloud] | Preview | Check slot flag | [Opt-in flags][cloudext] |
| [AlloyDB][alloydb] | Preview | Verify slot limits | [Opt-in modules][alloymods] |
| [Azure Flexible Server][azure] | Regional preview | Check limits | [Check list][azuremod] |
| [CloudNativePG][cnpg] | Operator supports 19 | Image dependent | Image dependent |
| [Supabase hosted][supabase] | Unconfirmed | Unknown | Unknown |

For other Azure products, check the exact product page. The Flexible Server
preview alone says nothing about HorizonDB or Cosmos DB for PostgreSQL.
On 14–18, the native 19 features do not apply. Review the separate `pg_repack`
and `pg_hint_plan` requirements for the installed version.

[sql]: https://github.com/jasonmassie01/pg_sage/blob/3970954cf8d/scripts/check-postgres19.sql
[support]: https://www.postgresql.org/support/versioning/
[repack]: https://www.postgresql.org/docs/19/sql-repack.html
[coreplan]: https://www.postgresql.org/docs/19/pgplanadvice.html
[storeplan]: https://www.postgresql.org/docs/19/pgstashadvice.html
[neon]: https://neon.com/guides/postgres-19-repack-plan-advice
[lakebase]: https://docs.databricks.com/aws/en/oltp/projects/postgres-version-support
[lakebasemods]: https://docs.databricks.com/aws/en/oltp/projects/extensions
[rds]: https://aws.amazon.com/about-aws/whats-new/2026/11/postgresql-19-amazon-rds-database-preview-environment/
[rdse]: https://docs.aws.amazon.com/AmazonRDS/latest/PostgreSQLReleaseNotes/postgresql-extensions.html
[aurora]: https://aws.amazon.com/about-aws/whats-new/2026/12/amazon-aurora-postgresql-19-rds-database-preview/
[cloud]: https://docs.cloud.google.com/sql/docs/postgres/db-versions
[cloudext]: https://docs.cloud.google.com/sql/docs/postgres/extensions
[alloydb]: https://docs.cloud.google.com/alloydb/docs/release-notes
[alloymods]: https://docs.cloud.google.com/alloydb/docs/reference/extensions
[azure]: https://learn.microsoft.com/en-us/azure/postgresql/configure-maintain/concepts-supported-versions
[azuremod]: https://learn.microsoft.com/en-us/azure/postgresql/extensions/concepts-extensions-by-engine
[cnpg]: https://cloudnative-pg.io/docs/1.31/supported_releases/
[supabase]: https://supabase.com/docs/guides/platform/upgrading
