# Fleet Mode

One pg_sage sidecar can watch many PostgreSQL databases. This page explains
how a fleet is put together: the control database, tenant boundaries, fleet
learning and its look-alike priors, leader election between sidecars, the
fleet LLM budget split, the health score, and the three fleet routes. For a
hands-on run, start with the [quickstart](quickstart.md) then [discover databases](#discover-databases-automatically).

The CI matrix covers PostgreSQL 14 to 19 for monitored databases and the
control database alike.

## Modes and the control database

| Mode | How you select it | Where the databases come from | Control database |
|---|---|---|---|
| standalone | the default; `--pg-url` or `postgres:` | the one monitored database | the monitored database |
| YAML fleet | `mode: fleet` with `databases:` | `databases:` in the YAML file | the first fleet database that started |
| meta-db fleet | `meta_db:` or `--meta-db` | rows in `sage.databases`, from the **Fleet** page or the API | the meta database |

With `meta_db` set, the mode is inferred; `mode: fleet` with `meta_db` also
runs a meta-db fleet, as in the walkthrough.

The control database holds what belongs to the fleet rather than to one
database: logins and sessions, MCP tokens, notification channels, standing
policy, the earned-trust ledger, fleet learning fingerprints and outcome
digests, and the leader lease. Each monitored database keeps its own
findings, actions and history (see
[Where pg_sage keeps its data](configuration.md#where-pg_sage-keeps-its-data)).

In meta-db mode, set `encryption_key` (or `SAGE_ENCRYPTION_KEY` /
`SAGE_ENCRYPTION_KEY_FILE`) before adding databases: database passwords are
stored encrypted in the meta database, and pg_sage refuses to store one
without a key. Keep the same key across restarts and across sidecars.

The meta database can be a managed service such as Amazon RDS or Cloud SQL.
It needs no extension: `pg_stat_statements` is only required on the
databases pg_sage monitors.

### Sharing the control database with a monitored database

Use a dedicated control database (the walkthrough creates `sage_meta`). A
meta database that is also monitored is supported, but it means:

- its `sage` schema holds the fleet's control data next to that database's
  own monitoring data;
- pg_sage writes to it continuously: a leader lease renewal every third of
  `fleet_learning.leader_lease_seconds` (every 10 s by default) and a
  fingerprint write every `fleet_learning.interval_minutes`, as well as
  logins, sessions and audit rows;
- its backups and restores carry the control data: a point-in-time restore
  of the application database also rolls back logins, the database registry
  and the trust ledger;
- when it is down, the whole fleet loses its dashboard logins and its
  database registry, not just that one database.

## Tenant boundaries (`tenant:` tags)

Fleet learning only compares databases inside one sharing boundary. A
database tagged `tenant=<name>` belongs to that tenant's boundary (the name
is case-insensitive); untagged databases share one boundary. Fingerprints,
look-alikes and priors never cross a boundary or a control database. Tags
are `databases[].tags` in YAML, or the tags of a database added on the
**Fleet** page.

A tag edit on a running database needs no restart: an edit saved on the
**Fleet** page applies at once, a change written to `sage.databases` by other
means applies at the next reconcile pass, and the next fingerprint cycle
regroups the database. At startup pg_sage logs the count of databases per
boundary, for example `fleet-learning boundaries: shared=1 tenant:acme=2`.

## Fleet learning

Fleet learning is on by default (`fleet_learning.enabled`). Every
`fleet_learning.interval_minutes` the leader sidecar fingerprints each
connected database and digests its verified action outcomes.

- **Fingerprints** hold hashes of shapes only: a table's column types in
  order, an index's method, uniqueness and key positions, and normalized
  query text with every literal and identifier replaced. No data, literals
  or names are stored unless you set `fleet_learning.include_names`.
- **Outcome digests** count each database's verified outcomes (improved,
  neutral, regressed) of the last 90 days by action class and table shape.

### Look-alikes

Two databases of the same boundary are look-alikes when their similarity
reaches `fleet_learning.lookalike_min_similarity` (default 0.6). Similarity
is the weighted overlap of table shapes (weight 0.5), query shapes (0.3)
and index shapes (0.2); a dimension empty on both sides, such as queries
without `pg_stat_statements`, is left out and its weight shared by the
others. A database is never its own look-alike.

### What look-alike priors may and may not do

When look-alikes hold at least `fleet_learning.min_prior_outcomes` verified
outcomes (default 3) for the same action class, first on the same table
shape and otherwise over every table, the proposal carries their evidence
as `lookalike_prior`, labelled "from look-alike databases".

A prior is evidence, never a grant. It may:

- be shown on the proposal, with the number of look-alike databases, the
  lowest similarity among them and their outcome counts;
- add caution: when look-alikes regressed, and at least as often as they
  improved, the proposal requires approval;
- order proposals that have no local calibration yet.

It may not raise confidence, lower the trust level a proposal needs, remove
an approval requirement, or let pg_sage act on a database it could not act
on alone. HIGH-risk actions always need approval, whatever the look-alikes
did.

### When fleet learning idles

Fleet learning idles until two connected databases share a boundary: a
standalone sidecar, a one-database fleet, or a fleet whose every database is
in a different tenant has nothing to compare. While it idles, the cycle
reads no catalog and no `pg_stat_statements` and writes nothing, and
pg_sage logs `fleet learning: skipped, no peer in boundary` once each time
it starts idling. The first cycle runs 2 minutes after startup, so the
fleet's databases can connect first. Within a minute of a second database
joining a boundary, the next cycle runs at once instead of waiting for
`fleet_learning.interval_minutes`. Fingerprints left from a fleet that
shrank stay readable until the next cycle that runs.

### Settings

Every `fleet_learning` key is an operator preference read at startup; none
widens what pg_sage may do or spend.

| Key | Default | Meaning |
|---|---|---|
| `fleet_learning.enabled` | `true` | Fingerprint the fleet, show look-alike evidence and fleet findings |
| `fleet_learning.include_names` | `false` | Also store table names with fingerprints, for drill-down |
| `fleet_learning.interval_minutes` | `60` | Minutes between cycles, 5-1440 |
| `fleet_learning.lookalike_min_similarity` | `0.6` | Similarity at which a peer is a look-alike, above 0 up to 1 |
| `fleet_learning.min_prior_outcomes` | `3` | Look-alike outcomes needed before a prior is shown, 1-1000 |
| `fleet_learning.fleet_finding_min_databases` | `3` | Databases a problem must be open on to be a fleet finding, 2-10000 |
| `fleet_learning.budget_split` | `need` | `need` or `even` (see [LLM budget split](#llm-budget-split)) |
| `fleet_learning.budget_floor_pct` | `50` | Smallest share under the need split, as % of the even share, 0-100 |
| `fleet_learning.budget_ceiling_pct` | `300` | Largest share under the need split, as % of the even share, 100-1000 |
| `fleet_learning.leader_lease_seconds` | `30` | Leader lease, 10-600; `0` turns election off |
| `fleet_learning.control_database` | empty | YAML fleet database that holds the leader lease; must name an entry under `databases:`; not used with `meta_db` (see [Leader election](#leader-election)) |
| `fleet_learning.orphan_scope_days` | `14` | Days after its lease expired that another scope's fingerprints, digests and lease row are deleted (a fleet whose database names changed, or that was retired), 1-3650; a scope without a lease row is kept |

## Leader election

Fleet-wide jobs run on one sidecar at a time: the fleet learning cycle,
audit chain verification, SIEM export, approval card follow-ups and the
agent governance reconcilers. The sidecars of a fleet elect that leader
through a lease row in the control database (`sage.fleet_leader_lease`),
one per fleet scope: `meta` for a meta-db fleet, `fleet:<hash of the
database names>` for a YAML fleet, `standalone:<database>` otherwise.
When `agents.control_database` puts agent governance state in another
database, the governance reconcilers elect their own leader there, under
the scope `agents:<fleet scope>`, so leadership and that state never sit
in different databases.

- The leader renews its lease every third of the lease (10 s by default).
  Each renewal is bounded to that third, so a stalled connection costs one
  renewal, not the TCP timeout.
- A leader that cannot renew stops acting as leader at its local deadline,
  four fifths of the lease (24 s by default), before the lease expires.
- Another sidecar takes over once the lease has expired, at its next
  renewal. The epoch then goes up by one, and a fleet learning write still
  in flight under the old epoch is refused (`fleet learning stopped: the
  leader lease moved to another sidecar mid-cycle`).
- A sidecar that shuts down releases its lease, so a follower takes over at
  its next renewal.
- Each approval card follow-up is claimed under the leader's lease epoch
  right before it is posted (`sage.approval_card_deliveries.followup_claim_epoch`).
  A claim only moves to the same or a newer epoch, or once it is 5 minutes
  old, and only while that lease is current, so a handover in the middle of
  a cycle does not post the same follow-up twice.
- A follower logs once per job that the job `runs on the leader sidecar of
  this fleet, not here (see /api/v1/fleet/leader)`.

Multi-sidecar HA needs a pinned control database. Without one, a YAML
fleet's control database is the first of its databases to connect, so a
sidecar that starts while that database is down takes its lease in another
database, where no other sidecar sees it, and two sidecars lead at once.
Pin it in one of two ways:

- point every sidecar at the same meta database (`--meta-db`) with the same
  `encryption_key`; or
- set `fleet_learning.control_database` to the same entry of `databases:` on
  every sidecar. The lease (and fleet learning state) then lives only in
  that database. While it is down every sidecar follows: none leads from
  another database, and fleet-wide jobs wait. A sidecar that started while
  it was down follows for its whole run (`/api/v1/fleet/leader` shows
  `leadership_refused` and why); restart it once the database is back.
  Logins still fall back to the first database that connects.

Give every sidecar network access to every monitored database. A YAML fleet
with election on and neither pin logs a WARN at startup (`multi-sidecar HA
needs a pinned control database`). If such a sidecar then sees another live
sidecar take or renew the lease, it refuses leadership for the rest of its
run and logs an ERROR naming the other holder; a lease left by a sidecar
that crashed is not live, and is taken over once it expires.
`/api/v1/fleet/leader` reports the control database the lease lives in
(`control_datname`, and `control_system_identifier` where the provider
allows `pg_control_system()`). `fleet_learning.leader_lease_seconds: 0`
turns election off, and every sidecar then runs every fleet-wide job: only
do that with a single sidecar.

The metrics `pg_sage_leader`, `pg_sage_leader_transitions_total` and
`pg_sage_leader_last_renew_age_seconds` show the election per scope; see
the [metrics reference](metrics.md#process-and-scrape).

## LLM budget split

With `llm.fleet_token_budget_daily` above 0, the fleet's daily token cap is
split between its databases, so one noisy database cannot drain it. Every 5
minutes pg_sage weighs each database by need:

```text
weight = 1 + min(open findings, 100) / 10
           + 2 * min(critical findings, 20)
           + 4 * min(unresolved incidents, 10)
```

Under `fleet_learning.budget_split: need`, each database gets a share in
proportion to its weight, but never less than
`fleet_learning.budget_floor_pct` or more than
`fleet_learning.budget_ceiling_pct` of the even share (cap divided by the
number of databases). Capacity freed by a ceiling goes to the others, and
the shares never add up to more than the cap. A database whose incidents
cannot be read is weighed by its findings alone. Under `even`, every
database gets the even share. `pg_sage_llm_fleet_budget_allocation_tokens`
and `pg_sage_llm_fleet_budget_used_tokens` show each database's share and
use.

## Health score

Each database tile shows a health score from 0 to 100 and the reasons
behind it (hover the score, or read the list under it). The same score and
reasons are in `status.health_score` and `status.health_reasons` of
`GET /api/v1/databases` and `GET /api/v1/metrics?database=<name>`.

| Condition | Effect on the score | Reason shown |
|---|---|---|
| Not connected | 0 | `disconnected: <error>` |
| Connected with an error | 0 | `error: <error>` |
| Each critical finding | minus 25 | `2 critical findings` |
| Each warning | minus 5 | `5 warnings` |
| No collector sample for more than 3 collector intervals | capped at 25 | `collector stale 42m` |
| Emergency stop active | none | `emergency stopped by alice` |

The interval is the one the database's collector runs at: its
`collector.interval_seconds` after any reload or self-config promotion, or
the circuit breaker's dormant interval while it is dormant. Before the
collector starts, the database's `collector_interval_seconds` is used, else
the global `collector.interval_seconds`. A database that has never been
sampled counts as stale only once it has been registered for more than 3
intervals, so a new database is not penalised while its first sample runs.
The score never goes below 0.

A database counts as **healthy** (`summary.healthy` and the
`pg_sage_fleet_healthy` gauge) when it is connected, has no error and
scores at least 50; every other database counts as degraded. Databases are
listed worst first, and by name among equal scores, so the tiles keep a
stable order; the `pg_sage_database_health_score` series are listed by
database name. The rule is the
same in every mode and on every provider.

### Overview summary

The Overview's top banner says "No open critical or warning cases" only
when every count below is 0 and no database is degraded. Otherwise it lists
the open work, critical first, with a link to **Cases**, or says that health
is not established and why. The counts are in `summary` of
`GET /api/v1/databases`, summed over every database in every mode:

| Field | Counts |
|---|---|
| `total_critical`, `total_warning` | open critical and warning findings |
| `incidents_critical`, `incidents_warning` | unresolved critical and warning incidents |
| `incidents_unknown` | databases whose incidents could not be read |
| `stale_collection` | databases with no collector sample for more than 3 intervals |
| `freshness_unknown` | databases not yet sampled in their first 3 intervals, or with no interval |

Each database row carries its own `status.incidents_critical`,
`status.incidents_warning` (`-1` while unknown: before the first read or
after a failed one) and `status.collection_freshness` (`fresh`, `stale` or
`unknown`). Incidents are read with the findings after each analyzer cycle,
under a 5 second timeout.

The **Top Cases** tab lists the five highest-ranked open cases of the
selected scope, each linking to its case, with the basis of its rank. It
names every database whose cases could not be read or were cut at the
read cap (the count then reads "at least"), and says "No open cases"
only when every database answered with none. See
[the cases response in a fleet](api.md#the-cases-response-in-a-fleet).

## HA role

Each tile also shows the database's HA role: `primary`, `replica`, or
`unknown` when the last check failed or is stale. It shows an `HA safe mode`
badge while role flapping holds autonomous actions; hover the badge to see the
last role change. `GET /api/v1/databases` reports the same values as
`status.ha_role`, `status.ha_safe_mode` and `status.ha_last_change` (the last
one is absent until a change is seen). Each database has one HA monitor, and
every part of pg_sage reads it. See
[HA role checks](configuration.md#ha-role-checks) for the checks and
`ha.check_interval_seconds`.

## Recurring across the fleet

The **Fleet** page lists the problems open on several databases at once,
from `GET /api/v1/fleet/findings` (the MCP `fleet_findings` tool reads the
same data). A problem is one category on one object, for example a
duplicate index on `public.orders`, open on at least
`fleet_learning.fleet_finding_min_databases` databases (3 by default).

pg_sage reads each database's open findings at most once a minute and
serves every viewer, page load and MCP call from that read, so the list can
be up to 60 seconds old. A database that could not be read is retried after
15 seconds and is listed under `errors` ("Not read" on the page) without
hiding the others. Up to 8 databases are read at a time, and a request
waits at most 15 seconds: a database still being read then is listed in
`errors` as `timed out`, and its read finishes in the background for the
next request.

Each database contributes at most its 500 newest open findings. A database
with more is named in `truncated` and on the page as "counts may be low
for", because a problem it shares may be among the findings not read.

## Staged rollouts (fleet canary)

A fix verified on one database can be rolled out to the others one database at a time
through the fleet canary (`POST /api/v1/sre/autonomy/rollouts`, started by an admin). Each
database is changed only where its own analyzer recommends the same statement, through its
own approval path, and judged by a number: its effect on the target queries' blocks per call,
net of the median change of the same queries on the databases not changed yet (the untreated
controls, matched by normalized statement text), or its own verification v2 effect when fewer
than two controls can be measured. The rollout halts and rolls back newest first when that
effect is above `sre.autonomy.canary.regression_limit_pct` (default 10), and waits
`sre.autonomy.canary.stage_wait_hours` (default 24) after each database's verdict before the
next. A database with no v2 number is judged by its verdict flag only, said so in its record.
The full behaviour and the stored records are in
[configuration.md](configuration.md#sage-sre-earned-autonomy).

```yaml
sre:
  autonomy:
    canary:
      canary_instances: 1
      regression_limit_pct: 10
      stage_wait_hours: 24   # 168 covers a full weekly cycle
```

## Finding a database

The Databases table is searched, filtered, sorted and paged by the sidecar,
so a fleet of 500 loads 50 rows at a time (**Load more** fetches the next 50).
The search box matches a name or a host, ignoring case and treating every
character literally. A tag chip (type `tier=prod`, or a bare tag such as
`critical`, and press Enter) keeps only databases that carry it; several
chips must all match. The Name, Execution Mode, Findings and Health headers
sort the table (click again to reverse). Tick rows, or the header box for
every shown row, to test their connections in one go (each row shows its
own result) or to set one `key=value` tag on all of them (**Set tag**: each
registration is read and written back with the tag added, through its own
`PUT /api/v1/databases/managed/{id}`, leaving its other fields and password
as they were). Changing the search, the tags or the sort clears the
selection. Registrations the sidecar is not running (disabled ones, for
example) are listed below the table. In YAML fleet mode the table is
searched, tag-filtered, sorted and paged the same way but is read-only:
it has no row selection, and you edit the YAML file to change a database.

### Remove a registration safely

An administrator can choose **Delete** in a managed row, check the alias,
registration number and full PostgreSQL endpoint, then choose **Remove**.
This removes the registration and stops monitoring that member. The underlying
PostgreSQL database stays in place. **Cancel** has focus when the dialog opens.
Escape closes the dialog until the request starts. If the connection drops,
**Refresh Fleet** reads the inventory again. Check the registration before
making another decision. A lost response leaves the outcome uncertain.

For the same check in an API client, read `GET /api/v1/databases/managed/{id}`
and retain `id_text` and `removal_key` together. Send the exact quoted key as
the `If-Match` header on `DELETE /api/v1/databases/managed/{id}`. Expect HTTP 200
with `ok: true` and the matching numeric ID. A changed target or malformed
condition returns 412. A missing registration returns 404. Legacy clients
that omit the header still address the current row by ID. They cannot check
for edits since a previous read. Both paths recheck the row under lock before
removing the reviewed registration. These calls require administrator access.

### Pick a database

From six databases the header scope picker is a search box. Type part of a
name or host and it asks the sidecar (`GET /api/v1/databases?q=...`, 50
names at a time, **Load more** for the next 50); arrow keys and Enter, or a
click, select one, and Enter alone selects an exact name or a single match.
With nothing typed it lists your five most recent databases first. **All
databases** is always offered. A smaller fleet keeps the plain list.

Type `tag:key=value` (or `tag:name` for a bare tag) to choose a **tag
scope**: every database with that tag. The URL then carries `?tag=`. The
Fleet page opens filtered by the tag; pages that cannot yet filter by tag
say "This page needs one database" and offer the whole fleet instead of
showing every database as if it were the tag. A link whose `?database=`
names a database you cannot see opens all databases and says so.

In the all-databases scope of a fleet of six or more, the home page and
Trust show the fleet as a summary instead of one block per database: the
first look as counts by grade with the worst ten listed, setup as "N of M
databases set up" with the incomplete ones ten at a time, Trust as level
counts per action class with the databases off the usual level listed, and
the scope strip as counts ("analyze on 41 databases"). Select a database to
see its detail.

## API routes

All these routes need a session with the viewer, operator or admin role.

### `GET /api/v1/databases` list parameters

Without parameters the route returns the whole fleet status, as it always
has. Any of these parameters turns the answer into one page of it,
computed in the sidecar over the databases the caller may see:

| Parameter | Meaning |
|---|---|
| `q` | Name or host contains this text (case-insensitive, literal). |
| `tag` | Repeatable. `key=value` matches that tag; a bare `name` matches a bare tag or any tag with that key. All must match. |
| `sort` | `name` (default), `health`, `open_issues`, `last_snapshot` or `mode` (execution mode). |
| `order` | `asc` or `desc`. Defaults: `asc`, except `open_issues` (`desc`). `health` and `last_snapshot` ascending put the worst first. |
| `limit` | 1-500, default 50. |
| `cursor` | The `next_cursor` of the previous page, with the same `sort` and `order`. |

The answer keeps `mode`, `summary` (still the whole visible fleet) and
`databases` (this page), and adds `total` (the matches), `total_capped`
(always `false`) and `next_cursor` (empty on the last page). A bad
parameter is a 400 that names it. The cursor is a position (the sort value
and the name), so a database removed between two pages is skipped and none
is repeated; one whose health changes between pages can move past the
cursor. The host is searched but not returned.
The samples below come from the walkthrough's two databases; your values
will differ.

### `GET /api/v1/fleet/findings`

`?min_databases=<n>` (2-10000) overrides
`fleet_learning.fleet_finding_min_databases` for one request; anything else
is a `400`. Findings are sorted by worst severity, then by how many
databases share them.

```bash
curl -b cookies.txt 'http://localhost:8080/api/v1/fleet/findings?min_databases=2'
```

```json
{
  "findings": [
    {
      "key": "duplicate_index|public.idx_orders_status_b",
      "category": "duplicate_index",
      "object_identifier": "public.idx_orders_status_b",
      "title": "Duplicate index public.idx_orders_status_b",
      "severity": "warning",
      "databases": 2,
      "last_seen": "2026-11-09T15:04:05Z",
      "occurrences": [
        {
          "database": "production",
          "id": 41,
          "category": "duplicate_index",
          "severity": "warning",
          "object_identifier": "public.idx_orders_status_b",
          "title": "Duplicate index public.idx_orders_status_b",
          "recommendation": "Drop the duplicate index",
          "last_seen": "2026-11-09T15:04:05Z"
        },
        {
          "database": "staging",
          "id": 17,
          "category": "duplicate_index",
          "severity": "warning",
          "object_identifier": "public.idx_orders_status_b",
          "title": "Duplicate index public.idx_orders_status_b",
          "last_seen": "2026-11-09T15:03:58Z"
        }
      ]
    }
  ],
  "min_databases": 2,
  "databases_scanned": 2,
  "errors": [],
  "truncated": []
}
```

A database that could not be read appears in `errors`, for example
`{"database": "staging", "error": "timed out"}`.

### `GET /api/v1/fleet/lookalikes`

`?database=<name>` is required (`400` without it, `404` for a database the
fleet does not have). The list is most similar first. It is empty before
the database's first fingerprint (so also while fleet learning has idled
since startup) and when `fleet_learning.enabled` is false.

```bash
curl -b cookies.txt 'http://localhost:8080/api/v1/fleet/lookalikes?database=production'
```

```json
{
  "database": "production",
  "lookalikes": [
    {"database": "staging", "similarity": 0.83}
  ]
}
```

### `GET /api/v1/fleet/leader`

The election status as this sidecar sees it. `epoch` and `deadline` belong
to this sidecar's own lease: a follower omits `epoch` and shows `deadline`
as `0001-01-01T00:00:00Z`. `last_error` is the last failed lease round
trip.

```bash
curl -b cookies.txt http://localhost:8080/api/v1/fleet/leader
```

```json
{
  "enabled": true,
  "scope": "meta",
  "self": "sage-host-4242-9f1c2a7b",
  "holder": "sage-host-4242-9f1c2a7b",
  "leader": true,
  "epoch": 3,
  "deadline": "2026-11-09T15:04:29Z",
  "lease_ttl": "30s",
  "transitions": 0,
  "last_renew": "2026-11-09T15:04:05Z"
}
```

With `fleet_learning.leader_lease_seconds: 0`, `enabled` is false and
`leader` is true: every sidecar runs the fleet-wide jobs.

## Several databases on one PostgreSQL instance

WAL and connection settings, and every `ALTER SYSTEM` or managed parameter
change (an RDS/Aurora parameter group, a Cloud SQL database flag), apply to
the whole instance, not to one database. When the fleet monitors several
databases of one instance, one of them owns those settings: the database
with the lowest fleet name among those whose configuration advisor is on.
Only the owner asks the model the WAL and connection questions (one model
call per interval for the instance, not one per database) and only it
proposes instance-wide changes. On the other databases:

- the WAL and connection sub-advisors do not run, and their open WAL and
  connection findings stay open as advisory guidance with
  `detail.instance_owner` naming the owner and no `recommended_sql`;
- an instance-wide change from the advisor or the tuning agent (for example
  `work_mem` or `autovacuum_*` through `ALTER SYSTEM`) is advisory with
  "instance settings are managed from database <owner>" and is never
  executed, nor turned into a managed-change proposal there.

Database-scope advice (rewrites, bloat, per-table storage parameters,
`ALTER DATABASE` settings) stays per database. When the owner is removed or
stopped the next database by name takes over on its next cycle. Its
advisory WAL and connection rows stay open until its own review of that
category runs, which then replaces them or, when it advises nothing for
them, resolves them.

The instance is identified by `pg_control_system().system_identifier`,
which needs `EXECUTE` on that function. Grant it to the monitoring role for
the exact identity:

```sql
GRANT EXECUTE ON FUNCTION pg_catalog.pg_control_system() TO sage_agent;
```

A physical standby shares its primary's system identifier but keeps its
own settings, so it is its own instance (keyed by identifier and address)
and never defers to its primary. Without the grant (some managed services
revoke it) the connection's `host:port` identifies the instance. A proxy
such as PgBouncer fronting several servers on one port then groups them
under one owner, which only withholds advice from the others. If the identity cannot be read at all (connection error) the
database is advised on its own and pg_sage logs why. The fleet status
(`GET /api/v1/databases`, `status.capabilities.instance_owner`) shows each
database's owner, whether it is the owner, and how the instance was
identified (`system_identifier` or `address`). The dashboard shows the same on each
database tile of the fleet overview and in the "Instance settings" column
of the Provider Readiness tab: "Owns the instance settings", "Instance
settings handled by <owner>", or "Instance owner unknown" with the reason
in the tooltip. Separate
pg_sage processes that monitor the same instance are not coordinated: each
elects its own owner. Single-database mode is unchanged.

## Discover databases automatically

A meta-db fleet can find members instead of waiting for them to be added
by hand (manual, CSV and config-file enrolment are unchanged). Discovery
is off by default:

```yaml
fleet:
  discovery:
    enabled: true
    max_enrolled: 10   # live discovered members, adopted ones included; 0 = candidates only
    ttl_hours: 72      # an unadopted member is disabled at its expiry
    sources:
      - name: prod-cluster
        type: cluster          # other databases on this member's server
        member: managed-a
        owner: team-db         # required: who answers for what it finds
        reuse_credentials: true
      - name: lakebase-dev
        type: lakebase         # endpoints of every branch of the project
        project: my-project
        owner: data-platform
      - name: aws
        type: rds              # PostgreSQL instances carrying the tag
        region: us-east-1
        tag_key: pg_sage
        tag_value: discover
        owner: platform
      - name: neon
        type: neon             # branches of a Neon project (empty: every project)
        project: my-neon-project
        database: neondb       # the database each branch candidate names
        owner: app-team
```

A `neon` source uses the Neon API key of `clone.neon.api_key`
(`SAGE_CLONE_NEON_API_KEY`) and only reads: the projects page (at most
100), and each project's branches and endpoints. A branch with no compute
endpoint, and pg_sage's own `sage-<purpose>-<8 hex>` rehearsal branches,
are left out. A listing Neon or Databricks throttles (429 or 5xx) fails
that source's run with the status and backs the source off for 10
minutes, doubling to an hour; the other sources still run.

Every 10 minutes each source lists at most 200 candidates. A cluster
source runs one read-only, timeout-bounded
`SELECT datname, shobj_description(oid, 'pg_database') FROM pg_catalog.pg_database
WHERE NOT datistemplate AND datallowconn` on the member's pool; templates
and the member's own database are left out.

Each candidate carries what its source knows: RDS instance tags (the
`creator` tag names its creator) and creation time; a Lakebase branch's
creation time (the SDK reports no creator); a Neon branch's creation time
and creator (`person:<name>` for the console, `agent:<creation_source>`
for anything else, so the stricter set applies when in doubt); and a
cluster database's pg_sage comment:

```sql
COMMENT ON DATABASE app IS 'pg_sage: creator=agent:builder owner=team-a tier=dev';
```

`creator=` names the creator, every other `key=value` is a tag. An empty
creator, a tag key over 64 characters or outside `A-Z a-z 0-9 _ . / -`,
or an item that is not `key=value` is dropped and logged once with the
reason (`fleet discovery: ignored`); it never makes a database look
agent-created. What a source reports is kept in
`sage.discovered_databases` (one row per source and external id, so two
sidecars on one meta database make no duplicates).

Only a cluster source with `reuse_credentials: true` enrols: the candidate
is added with the member's role, one connection, trust `observation`,
execution `approval`, its tags and an `expires_at`. Lakebase, RDS and Neon
candidates stay candidates; add them by hand when you want them. A
database that is already a member is never enrolled twice. One whose
enrolment fails (a role without CONNECT, say) goes back to `candidate`
with its error and is retried after the untried ones.

Enrolment goes by [policy set](policy-sets.md#enrollment). Each candidate
is matched to the highest-priority set its tags, creator and source match
(`agent-created` for `creator=agent:*`, else `default`), and each set
enrols on its own cycle: every `enrollment.interval_minutes` (default 10,
at least 2), at most `enrollment.per_cycle` (default 5, at most 20), owned
by its `enrollment.owner` rule and expiring after its `ttl_hours` (0 is
`fleet.discovery.ttl_hours`). Discovery then wakes as often as the
shortest set interval. A candidate that ties between two sets, or matches
none, is not enrolled and the reason is logged. Once enrolled, the
member's first Sage Review is asked for at once (the review queue's
`enrollment` trigger, key `discovered`) instead of after two weeks of
rollups, and discovery records when it was enrolled, first graded and
first met its set's grade requirements (`sage.discovered_databases`
`enrolled_at`, `first_graded_at`, `baseline_at`). A member not graded
within the set's `enrollment_deadline_hours` (or its shortest grade
`within_hours`) is logged once as overdue. The Discovered list
(`GET /api/v1/databases/discovered`) shows each row's `set_name`, `tags`,
`creator` and milestones, and `enrollment`: per set, the seconds from
creation to enrolment at p50 and p95 and the share at baseline within 24
hours. `/metrics` exports the same as `pg_sage_fleet_enroll_seconds{set,
quantile}` and `pg_sage_fleet_baseline_24h_ratio{set}`.

A discovered member is not trusted further by being found. Until an owner
adopts it, a trigger on `sage.databases` rejects any trust-level or
execution-mode change (`PUT /api/v1/config/databases/{id}` answers 409
Conflict, the store `ErrDiscoveredTrust`); discovery
itself has no path that changes either. In the fleet page's **Discovered**
tab an admin can **Adopt** an enrolled member (its expiry is cleared and
its trust can then be raised the usual way), **Extend 24h**, or **Ignore**
a candidate. An unadopted member is disabled at `expires_at` exactly; one
its source stops reporting is disabled and marked `gone` (never on the
source's first listing in a process, a failed listing or one cut at the
cap). A failing source (an RDS 403, say) keeps its previous candidates and
shows its error on the tab. Every enrolment, adoption, extension, ignore,
expiry and gone is recorded in `sage.config_audit` under
`fleet.discovery.*`. Standalone and YAML fleets ignore the setting and log
that they do.

## Observe-only members

A meta-db fleet holds two tiers of member. A **full** member gets its own
runtime (collector, analyzer, executor, pools). The 50-member cap of
`sage.databases` applies to full members only. An **observe-only** member
gets no runtime, no executor, no model calls and no goroutine of its own.
A fleet can hold up to 2,000 observe-only members next to its 50 full ones.
Agent-created fleets with hundreds of small databases enroll their members
observe-only. After enrollment,
[review periodic visits in the Inbox](observe-coverage.md#review-visits-from-the-inbox)
to verify access checks and find missed visits, even before adding a full
member. Reading a visit never promotes a database.

- **Enrollment.** Each policy set's `enrollment.tier` decides the tier its
  discovered members get. The seeded `agent-created` set is observe-only
  unless it says otherwise, and every other set is full. An observe-only
  set keeps enrolling past `fleet.discovery.max_enrolled`, which bounds full
  members only. The store refuses the 2,001st observe-only member
  ("maximum of 2000 observe-only databases reached").
- **Sweeping.** One fleet-level sweeper visits the enabled observe-only
  members in rounds, every 15 minutes and 4 at a time. Each visit opens one
  connection and closes it at the end. The connection is read-only, has
  `application_name` `pg_sage observe` and a 1 s `lock_timeout`, and gives
  each statement 5 s. A visit runs the first look with only the exposure
  detectors (AP-01..05, AP-15, AP-17) as its agent posture section, plus the
  settings probe. It then grades the member with review-01's deterministic
  rubric, and takes the sprawl census's reading: one `pg_stat_statements`
  read of the calls by roles other than pg_sage's, and the database size.
  Checks that need a runtime (findings, restore drills, schema lint)
  grade `unknown`, never `pass`. The subset covers too little of the rubric
  for an overall letter, so the per-dimension letters are what discovery's
  baseline checks. Nothing is written to a swept member. The newest sweep of
  each member is in `sage.observe_sweeps` (`ok`, `unreachable` or `failed`,
  with the error). The rounds are in `sage.observe_rounds`: start, end,
  counts and the most members visited at once, kept for 30 days. Each round
  is also logged under `observe-only`. A member that cannot be reached is
  marked `unreachable`, and the round goes on.
- **Promotion.** A set that says `enrollment.tier: full` promotes the
  observe-only members it matches. A promoted member counts against the 50
  and gets its runtime on the next meta reconcile. At the cap it stays
  observe-only, is still swept, and the refusal is logged. A failed policy
  read never promotes. Demoting a member (setting `tier` back to
  `observe_only`) removes its runtime on the next reconcile. Disabling it
  stops its sweeps.
- **No actions.** Only full members can have actions.
  `POST /api/v1/actions/execute` refuses an observe-only member with 409
  Conflict "observe-only member". It does so even while a runtime of that
  name is still draining after a demotion.

review-04b's fleet rollup does not cover observe-only members yet.

### Sprawl census

Once a month the fleet leader of a meta-db fleet takes a census of every
database: full members, observe-only members, and discovered databases
that were never enrolled. Each row in `sage.sprawl_census` has the owner,
the creator (`agent:...` or `person:...`, from discovery), the creation
time, the last real activity, the size and the monthly storage cost.

- **Real activity** is review-02f's idle-database rule: workload calls,
  with pg_sage's own statements left out. A full member is read from its
  query rollups (evid-01) by day. An observe-only member is read from the
  sweeper's per-round readings of `pg_stat_statements`, counting only the
  calls by roles other than pg_sage's. Their newest reading is in
  `sage.sprawl_activity`. `pg_stat_database.xact_commit` is not used,
  because pg_sage's own reads raise it. Without `pg_stat_statements` the
  row is `unmeasured`.
- **Cost** is the size at the `cost.rates` storage rate for the member, in
  the entry's currency. With no rate the row reads `unpriced` and says why.
  pg_sage ships no price tables.
- **The number.** Each run in `sage.sprawl_census_runs` stores the reuse
  share. It is the share of agent-created databases, at least 7 days old,
  with any real activity 7 or more days after creation. A database whose
  7th day pg_sage did not observe is left out of the share, as unknown.
  The run also counts its TTL proposals, and it is logged under `census`.
- **TTL proposals.** A discovered member that no owner has adopted, and
  that had no real activity in 30 days, gets the proposal "no real activity
  in N days: propose TTL 7 days". The proposal is an inbox item of kind
  `advice`, decided by an operator. Adopting the member withdraws it. A
  person's database is listed but never proposed. pg_sage deletes nothing,
  and there is no delete action.
- **Runs.** The leader checks every hour. One run is kept per UTC month,
  so a leader change never writes two. A run left unfinished for an hour is
  taken over. Runs older than 400 days are pruned with their rows.
- **Limits.** A database discovered but never enrolled has no connection,
  so its activity and size are unknown unless a cloud adapter reports them.
  An unreachable member is listed `unreachable`, and the run goes on.
