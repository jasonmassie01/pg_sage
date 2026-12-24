# Repair a database alias without starting a worker

A **database alias** is the name you select in Fleet and the API. Give each member
its own alias. Use 1 to 63 ASCII letters, digits, underscores, hyphens or periods.
Spelling is case sensitive. The exact strings `all`, `.` and `..` are reserved.
The first selects the fleet on some routes. Browsers can remove the other two
from paths. `ALL`, `orders.eu` and `prod-1` are valid.

The **physical database name** is the PostgreSQL identifier sent to the server.
It can still be `all`, `.`, `..`, or another valid PostgreSQL name. For example,
keep the target `all` and use `orders-prod` as the alias. Do not rename PostgreSQL.

## Check the source first

- **Standalone** keeps a usable implicit alias. If the physical name cannot be a
  selector, the sidecar derives `standalone-` plus 48 hexadecimal characters
  from the exact name. Read the actual alias in `GET /api/v1/databases`.
  Recheck any saved links and automation that refer to the old alias.
- **YAML** rejects an unusable explicit `databases[].name` with its position.
  Change only `name`, preserving `database` and the connection settings. Review
  old and new permissions and outstanding actions before loading that change.
  Update any matching cluster discovery `member` references. The discovery
  source name is a prefix. Generated member aliases include a unique row ID.
- **Meta database** keeps historical records. An invalid alias cannot start a
  runtime or receive an observation visit, even when its stored `enabled` is true.
  Healthy siblings continue to run. A previous version of the sidecar could
  still act on a shared control database. Upgrade or stop those processes first.

## Repair a managed registration

1. As an admin, open **Fleet**, clear any filters and find the registration
   under **Registered but not running**. Record the ID, host, port, physical
   database, current alias and whether it was enabled before the repair.
2. Select **Rename registration**. Choose a new alias with no prior associations.
   Check the displayed host and database, then choose **Rename and keep offline**.
3. Refresh and verify the same registration ID and target with the new alias
   and `enabled: false`. Only the alias, enabled flag and revision change.
   No credentials are opened and no connection is made to the managed database.

For an API client, read the admin-only `GET /api/v1/databases/managed/{id}`.
An unselectable name has an `alias_error` message. Use the returned `id_text`
unchanged as the positive decimal ID in `PUT /api/v1/databases/managed/{id}`.
Copy `name` into `previous_name` and copy `updated_at` exactly, including fractions.
Send only this object, substituting the actual values.

```json
{
  "alias_repair": {
    "previous_name": "all",
    "updated_at": "2026-12-22T11:14:22.143992Z",
    "name": "orders-prod",
    "keep_offline": true
  }
}
```

A successful request returns the updated record with HTTP 200. Malformed, mixed
or incomplete requests return 400. Only admins can repair a record. A 409 means
the record changed, the alias is unavailable, or the old runtime is still attached.
A destination with existing user grants is unavailable. After any uncertainty,
read the registration again by ID and compare the target before trying another name.

## Review before returning to service

The repair does not reassign grants, cancel approvals, rewrite old handoffs,
clear stop latches or move queued actions. Existing records tied to an ID or
physical database can survive the rename. Keep the member offline until its owner
has checked both aliases, ID-based references, policy sets, grants, discovery
ownership, outstanding actions and approvals in the control and monitored databases.
Resolve or cancel stale work through the normal authorized workflow. Record the
review and replace any old links. Leave the member disabled if anything is unresolved.

For a discovered registration, check adoption, source and expiry with its owner.
Use the discovery lifecycle. Do not bypass expiration with a manual enable.
For a previously enabled **manual** registration, a control database administrator
can restore observation after the review. The repair form deliberately cannot enable
it. Use a PostgreSQL client with bound parameters on the control database. Supply
the ID, new name, post-repair `updated_at`, host, port and physical database in
that order. The statement sets observation trust and manual execution.

```sql
UPDATE sage.databases SET enabled=true, trust_level='observation', execution_mode='manual',
    updated_at=clock_timestamp()
WHERE id=$1 AND name=$2 AND updated_at=$3 AND NOT enabled
  AND host=$4 AND port=$5 AND database_name=$6 AND discovered_source IS NULL
  AND name COLLATE "C" ~ '^[A-Za-z0-9_.-]{1,63}$' AND name NOT IN ('all', '.', '..')
  AND NOT EXISTS (SELECT 1 FROM sage.user_database_grants WHERE database_name=$2)
RETURNING id, name, host, port, database_name, trust_level, execution_mode, updated_at;
```

Expect exactly one returned row. If none is returned, refresh and review the
changed registration. Check the next reconciliation or periodic visit and verify
the physical target and status. Review any request for higher trust or automatic
execution separately in Settings.
