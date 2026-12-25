# Azure HorizonDB

Use the direct HorizonDB endpoint with certificate and hostname verification.
pg_sage recognizes cluster and pool names under `horizondb.azure.com`. For a custom
hostname the SQL probe also looks for the registered `horizondb_managed_disk.version`
or `horizondb_wait_stats.enabled` setting. Both were visible to a monitoring role on
the tested PostgreSQL 17 writer. These catalog markers can change across service versions.

If you need to specify a platform, use `postgres.provider: horizondb` or set
`provider: horizondb` on the individual fleet database. Leave `cloud_resource.azure`
and the [Flexible Server](azure.md) settings unset for that target. The two services share some
role and parameter names.

## What pg_sage does

The sidecar reads PostgreSQL statistics, evaluates catalog checks and can run Senior DBA
reviews. Use a separate database owner to provision the pg_sage schema as needed.
A read-only monitoring login by itself cannot initialize or persist the review tables.

HorizonDB has no pg_sage action grants or cloud management adapter. Setting changes
are guidance for the operator. There is no automatic parameter update, Flexible Server
restore, provider index feed, Azure Monitor metrics integration or server log ingestion
for this provider. A loaded auto_explain module does not give the sidecar log access.

## Query statistics

Have the administrator review the [pool parameter group][parameters]. Check which pools
share that group before editing it. Preserve existing entries in list-valued parameters.

1. Allow `pg_stat_statements` in `azure.extensions`.
2. Check the effective `shared_preload_libraries` on the writer. If required, add
   `pg_stat_statements` and schedule a pool restart to apply the static change.
3. Check that `pg_stat_statements.track` is `top` or `all`.
4. Install the extension in each target database using an authorized role.
   Verify it can actually be read from the monitoring login.

```sql
SHOW shared_preload_libraries;
SELECT current_setting('pg_stat_statements.track', true);
SELECT count(*) FROM pg_stat_statements;
```

A row in `pg_available_extensions` does not establish that a pool permits installation.
Check the [extension requirements][extensions] before relying on optional modules.

## Startup on a remote writer

Monitor the first completed analysis cycle as well as the readiness endpoint.
In our PostgreSQL 17 trial, the size query over 202 pg_sage tables took about
1.2 to 5.2 seconds. The default 500 ms query timeout canceled that reading and
left the self-cost measurement unavailable. The sidecar continued collecting.

If the log names this query, measure it on your pool before changing
`safety.query_timeout_ms`. A 15,000 ms setting on the isolated test instance
allowed both cold and warm readings. It affects other bounded queries too.
Expect startup probes to need time during schema initialization.

## Live readiness check

Use a disposable endpoint. Set `SAGE_TEST_HORIZONDB_DATABASE_URL` to the direct DSN
with `sslmode=verify-full` and the trusted CA certificate. Supply a login with
`pg_monitor` and without superuser, role creation or database creation privileges.
Keep credentials out of shell history and source control. Run from `sidecar`.

```sh
go test -cover -count=1 -v -tags=cloudlive \
  -run '^TestLiveHorizonDBIdentityAndReadiness$' ./cmd/pg_sage_sidecar
```

The test checks the actual client handshake, reports the independent backend TLS flag,
and requires both identification paths and an action policy that grants nothing.
The scheduled live model fixture creates separate scratch databases and needs a
dedicated test administrator. Never point it at a production cluster.

[parameters]: https://learn.microsoft.com/en-us/azure/horizondb/parameters/concepts-parameters
[extensions]:
  https://learn.microsoft.com/en-us/azure/horizondb/extensions/concepts-extensions-considerations
