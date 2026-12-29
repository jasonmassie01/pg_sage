# Installation

pg_sage runs as a standalone program or a container. For a first installation, start with
the [Quickstart](quickstart.md). If you are upgrading from 2.6.2, read the
[upgrade and recovery instructions](deep-review.md#upgrading-from-262) first.
Keep the pre-upgrade database backups and encryption key. Running an older binary
against a migrated database can bypass the new approval and execution records.

---

## Download Binary

Use an empty directory. [Download and verify the archive](#verify-a-release) for your
platform before extracting it. Choose `amd64` for Intel or AMD and `arm64` for Arm.
Check that `--version` shows `2.7.1` and `sql-ast: libpg_query`.

### Linux (amd64)

```bash
tar -xzf pg_sage_linux_amd64.tar.gz
./pg_sage --version
```

Use `pg_sage_linux_arm64.tar.gz` on Arm.

### macOS (arm64)

```bash
tar -xzf pg_sage_darwin_arm64.tar.gz
./pg_sage --version
```

Use `pg_sage_darwin_amd64.tar.gz` on Intel.

### Windows

On x64, extract the verified archive in PowerShell.

```powershell
Expand-Archive -LiteralPath .\pg_sage_windows_amd64.zip -DestinationPath .\pg_sage
.\pg_sage\pg_sage.exe --version
```

For releases without a Windows archive, use Docker or build from source.

---

## Docker

Use the [signed image](#verify-the-image) for the version you verified. This example
binds the dashboard and metrics to the host's loopback interface. On a shared host,
follow the [deployment guide](deployment.md) to keep credentials out of shell history.

```bash
docker run -d --name pg_sage --restart unless-stopped \
  -e SAGE_DATABASE_URL="postgres://sage_agent:YOUR_PASSWORD@host:5432/db?sslmode=require" \
  -e SAGE_PROMETHEUS_ADDR=0.0.0.0:8187 \
  -v pg_sage_data:/var/lib/pg_sage \
  -p 127.0.0.1:8080:8080 -p 127.0.0.1:8187:8187 \
  ghcr.io/jasonmassie01/pg_sage:2.7.1
```

Back up the generated encryption key in `pg_sage_data` separately. Reuse the volume
when replacing the container so saved credentials remain readable.

The image is published for linux/amd64 and linux/arm64 (one manifest list;
Docker pulls the image for your platform, including Graviton and Apple
silicon).

Then read the generated admin password from container logs:

```bash
docker logs pg_sage 2>&1 | grep 'INITIAL ADMIN PASSWORD'
```

---

## Verify a Release

Releases are signed keyless with [Sigstore](https://www.sigstore.dev/) by
this repository's CI workflow, with the same identity and issuer as the
signed bench reports. `checksums.txt` lists the SHA-256 of every archive and
`checksums.txt.sigstore.json` is its signature bundle. Each archive also has
an SPDX SBOM, `<archive>.sbom.json`. The release workflow checks the version and
libpg_query parser in each signed archive on its native platform before publication.

Install [cosign](https://docs.sigstore.dev/cosign/system_config/installation/).
Use a new directory. Stop if a download, signature or archive check fails.
When installing another release, change both the download tag and certificate identity.

### Linux and macOS

Set `archive` to the file for your platform. This example uses Linux on Intel or AMD.

```bash
(
set -eu
base=https://github.com/jasonmassie01/pg_sage/releases/download/v2.7.1
archive=pg_sage_linux_amd64.tar.gz
for file in checksums.txt checksums.txt.sigstore.json "$archive"; do
  curl -fsSL -O "$base/$file"
done
cosign verify-blob --bundle checksums.txt.sigstore.json \
  --certificate-identity "https://github.com/jasonmassie01/pg_sage/.github/workflows/ci.yml@refs/tags/v2.7.1" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  checksums.txt
if command -v sha256sum >/dev/null; then
  sha256sum --ignore-missing -c checksums.txt
  digest=$(sha256sum "$archive")
else
  digest=$(shasum -a 256 "$archive")
fi
grep -Fx "$digest" checksums.txt
)
```

Expect `Verified OK` and a line containing the SHA-256 digest and your exact archive name.
Then [extract the archive](#download-binary).

### Windows PowerShell

```powershell
$repo = "https://github.com/jasonmassie01/pg_sage"
$tag = "v2.7.1"
$archive = "pg_sage_windows_amd64.zip"
$cosign = Get-Command cosign -CommandType Application -ErrorAction Stop
foreach ($file in @("checksums.txt", "checksums.txt.sigstore.json", $archive)) {
    Invoke-WebRequest "$repo/releases/download/$tag/$file" -OutFile $file -ErrorAction Stop
}
& $cosign.Source verify-blob --bundle checksums.txt.sigstore.json `
    --certificate-identity "$repo/.github/workflows/ci.yml@refs/tags/$tag" `
    --certificate-oidc-issuer https://token.actions.githubusercontent.com checksums.txt
if ($LASTEXITCODE -ne 0) { throw "Signature check failed" }
$digest = (Get-FileHash -Algorithm SHA256 $archive -ErrorAction Stop).Hash.ToLowerInvariant()
if ((Get-Content checksums.txt -ErrorAction Stop) -notcontains "$digest  $archive") {
    throw "The archive does not match the signed checksums"
}
"Verified $archive"
```

After `Verified pg_sage_windows_amd64.zip`, [extract the archive](#windows).

### Verify the image

Each image tag is a manifest list (linux/amd64 and linux/arm64) signed
keyless the same way, and each platform image carries BuildKit provenance
(`mode=max`) and an SBOM. Release tags drop the `v` (`2.7.1`, `2.7`,
`latest`):

```bash
workflow=https://github.com/jasonmassie01/pg_sage/.github/workflows/ci.yml
cosign verify ghcr.io/jasonmassie01/pg_sage:2.7.1 \
  --certificate-identity "$workflow@refs/tags/v2.7.1" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
docker buildx imagetools inspect ghcr.io/jasonmassie01/pg_sage:2.7.1 \
  --format '{{ json .Provenance }}'
```

`:edge` and `:sha-*` images from master are signed with the identity
`https://github.com/jasonmassie01/pg_sage/.github/workflows/ci.yml@refs/heads/master`.

---

## Database User Setup

pg_sage needs a database user with monitoring and limited DDL privileges. Run this on your target database:

```sql
CREATE USER sage_agent WITH PASSWORD 'YOUR_PASSWORD';
GRANT pg_monitor TO sage_agent;
GRANT pg_read_all_stats TO sage_agent;
GRANT CREATE ON SCHEMA public TO sage_agent;    -- new objects in this schema
-- CREATE INDEX and CREATE STATISTICS need table ownership; for autonomous index work:
-- GRANT <table owner role> TO sage_agent;
GRANT pg_signal_backend TO sage_agent;           -- for query termination
CREATE EXTENSION IF NOT EXISTS pg_stat_statements;

-- pg_sage keeps its state in the sage schema. sage_agent cannot create
-- schemas without CREATE on the database, so create it for the agent:
CREATE SCHEMA IF NOT EXISTS sage AUTHORIZATION sage_agent;
```

`pg_stat_statements` must also be preloaded (`shared_preload_libraries = 'pg_stat_statements'`). Most managed services have this enabled by default. The end-to-end test `TestDocumentedQuickStart` runs the SQL block above verbatim, so keep it runnable.

At startup pg_sage checks each prerequisite and logs what it could not confirm:

- **Query text.** Without `pg_read_all_stats`, `pg_stat_statements` shows `<insufficient privilege>` for other roles' statements. pg_sage asks the server the same question `pg_stat_statements` does: `SELECT pg_has_role(current_user, 'pg_read_all_stats', 'USAGE')` on PostgreSQL 15+ (the role must inherit it, so a `NOINHERIT` member does not count), `'MEMBER'` on PostgreSQL 14. A superuser passes. When it is false the sidecar logs a `GRANT pg_read_all_stats` warning and the first look shows a "Query text is hidden" finding. Managed roles that are not superusers (RDS, Cloud SQL) need the grant.
- **Extension schema.** pg_sage finds the schema each extension it reads (`pg_stat_statements`, `pgstattuple`, `hypopg`) was created in from `pg_extension` and names every object of it qualified by that schema, in every reader (collector, analyzer, tuner, executor checks, Ask Sage and MCP tools), so no extension needs to be on the role's `search_path`. The collector re-reads the schema on each capability refresh, so an extension created or moved after startup is followed from the next cycle.
- **pg_sage's own search_path.** Every pg_sage session runs with `search_path = pg_catalog, pg_temp`, set after connect, so an `ALTER ROLE <pg_sage role> SET search_path` (or a database-level one) no longer changes anything pg_sage reads, and nothing planted in `public` runs in its sessions. It needs no privilege and applies on PostgreSQL 14-19 and every managed provider. Through PgBouncer, pool pg_sage's connections in session mode. See [Security](security.md).
- **WAL and planning-time columns** (`pg_stat_statements` 1.9+, shipped with PostgreSQL 14). If the check itself fails, for example on a 5-second timeout, the sidecar logs a WARN naming the cause, and per-query WAL usage or planning time is not collected until it restarts. Without `pg_stat_statements`, monitoring runs degraded: the first look lists the exact steps to enable it on your provider.

### Optional: a separate action role

To keep probes from running with owner rights, give pg_sage a second role for its
actions and point `action_dsn` (`postgres.action_dsn`, or `databases[].action_dsn` in a
fleet) at it. The main role then needs only `pg_monitor` and the `sage` schema; the action
role gets the table owner memberships, `pg_maintain`, `pg_signal_backend` and
`pg_read_all_stats`. See
[separate observation and action roles](security.md#separate-observation-and-action-roles-action_dsn).

---

## Running with Connection URL

The simplest way to start -- observation mode, no LLM:

```bash
./pg_sage --pg-url "postgres://sage_agent:YOUR_PASSWORD@your-instance:5432/postgres"
```

This starts the collector, analyzer, authenticated API+dashboard on `:8080`,
and Prometheus metrics on `:8187`.

On first start, pg_sage creates the first admin user and prints the initial
password to stderr:

```text
first admin created — email: admin@pg-sage.local  password: [redacted, see stderr]
*** INITIAL ADMIN PASSWORD: <copy this value> ***
```

Open `http://localhost:8080` and sign in as `admin@pg-sage.local` with it.
pg_sage then asks you to choose your own password (12 to 72 bytes) before
anything else; see [Passwords](security.md#passwords). API calls under `/api/v1/`
require the `sage_session` cookie returned by `/api/v1/auth/login`.

---

## Running with Config File

Create a `config.yaml` with the settings below. Set `SAGE_LLM_API_KEY` and
`SAGE_LLM_MODEL` to your provider key and a supported model ID for this endpoint.
For an installation without AI, omit the `llm` section and leave the variables unset.

```yaml
mode: standalone

postgres:
  host: your-instance-ip
  port: 5432
  user: sage_agent
  password: YOUR_PASSWORD
  database: postgres
  sslmode: require
  max_connections: 2

collector:
  interval_seconds: 60

analyzer:
  interval_seconds: 600

trust:
  level: observation

llm:
  enabled: true
  endpoint: "https://generativelanguage.googleapis.com/v1beta/openai"
  model: "${SAGE_LLM_MODEL}"
  api_key: ${SAGE_LLM_API_KEY}
  optimizer:
    enabled: true

prometheus:
  listen_addr: "0.0.0.0:8187"
```

```bash
./pg_sage --config config.yaml
```

---

## Build from Source

Requires Go 1.26+ and Node.js 22+. Releases are built with the Go release named
by the `toolchain` line in `sidecar/go.mod` (Go 1.27.5); with the default
`GOTOOLCHAIN=auto` the `go` command fetches that release automatically.
A C compiler (gcc or clang) is also needed: with cgo the binary links
libpg_query, which checks every executor statement against its PostgreSQL
parse tree. Without a C compiler the build still succeeds, but that layer is
left out; `pg_sage --version` then reports `sql-ast: unavailable`, startup
logs a warning, and changes pg_sage would make on its own wait for operator
approval instead. Release binaries and Docker images always include it.


```bash
git clone https://github.com/jasonmassie01/pg_sage.git
cd pg_sage/sidecar
cd web && npm ci && npm run build && cd ..
go build -o pg_sage ./cmd/pg_sage_sidecar
./pg_sage --pg-url "postgres://sage_agent:YOUR_PASSWORD@host:5432/postgres"
```

---

## Verifying the Installation

Check that the process is alive and ready to serve requests.

```bash
curl -fsS http://localhost:8080/health
curl -fsS http://localhost:8080/ready
```

If `/ready` returns HTTP 503, inspect the [readiness checks](deployment.md)
and startup log before enabling automatic work. Once ready, [sign in](quickstart.md#3-sign-in),
change the initial password and confirm the expected database has a fresh collection.

Connect to your database and check the sage schema:

```sql
-- Findings appear after the first analyzer cycle (~600 seconds)
SELECT category, severity, title
FROM sage.findings
WHERE status = 'open'
ORDER BY severity;
```

You should see findings for any detected issues (duplicate indexes, unused indexes, slow queries, sequence exhaustion, etc.).

---

## Supported Platforms

The self-managed CI matrix includes PostgreSQL 14 to 19. Managed services have their own
version ranges and support dates. PostgreSQL 14 remains compatible with pg_sage, but
[community support](https://www.postgresql.org/support/versioning/) ended on 2026-11-12.
Plan an upgrade and check your provider's support dates.

For preview status, module availability and an inventory on a disposable copy,
see [PostgreSQL 19 by provider](postgres-19-providers.md).

| Platform | PG Versions | Status |
|----------|-------------|--------|
| Google Cloud SQL | 14, 15, 16, 17 | Verified |
| Google AlloyDB | 17 | Verified |
| Self-managed | 14-19 | CI matrix configured. PostgreSQL 19 qualification in progress. |
| Amazon Aurora | 14-17 | Supported |
| Amazon RDS | 14-17 | Supported |
