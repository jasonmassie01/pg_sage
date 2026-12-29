# Start with pg_sage

Create a role, start pg_sage and answer five questions. It reads database statistics
and stores its own records in the `sage` schema. It leaves application tables alone
until you allow changes.

For a new installation, choose a [supported server](installation.md#supported-platforms).
You need an admin role to set up access. The CI matrix includes PostgreSQL 14 to 19.
PostgreSQL 19 qualification is in progress.

PostgreSQL 14 remains compatible. Community support ended on 2026-11-12.
If you use it, plan an upgrade and check your provider's support dates.

## 1. Create a role for pg_sage

Run the following in the database you want to watch. Replace `YOUR_PASSWORD` with a long,
random password of letters and digits. Use the same password and database in step 2.

<!-- test: role -->
```sql
CREATE ROLE sage_agent LOGIN PASSWORD 'YOUR_PASSWORD';
GRANT pg_monitor TO sage_agent;
GRANT sage_agent TO CURRENT_USER;
CREATE SCHEMA IF NOT EXISTS sage AUTHORIZATION sage_agent;
GRANT SELECT ON ALL SEQUENCES IN SCHEMA public TO sage_agent;
CREATE EXTENSION IF NOT EXISTS pg_stat_statements;
```

If one of the last two lines fails, continue and review the database checks during setup.
For query history, the server also needs to load `pg_stat_statements` at startup.

The membership grant lets you create the schema for the new role. If another user runs
`pg_dump`, make sure that user can read the new schema. Exclude it with `-N sage`
only if you back up pg_sage separately or accept losing its records.

### Optional access for index advice

PostgreSQL may hide useful statistics and plans when the role cannot read your rows.
You can decide later in setup. For one schema, you can grant read access to existing
tables and repeat the second line as new tables arrive.

<!-- test: role-read-schema -->
```sql
GRANT USAGE ON SCHEMA public TO sage_agent;
GRANT SELECT ON ALL TABLES IN SCHEMA public TO sage_agent;
```

A broader alternative gives read access across **all databases on the server**.
Use this only if that scope is appropriate. Row security still applies.

<!-- test: role-read-all -->
```sql
GRANT pg_read_all_data TO sage_agent;
```

## 2. Start pg_sage

Pick one command for your computer. Replace the host, database and password. Keep the
command private. Shell history and container inspection can reveal connection strings.
For a shared host, use a restricted password file and the [deployment guide](deployment.md).

### Docker with a remote database

<!-- test: docker-remote -->
```bash
docker run -d --name pg_sage --restart unless-stopped -p 127.0.0.1:8080:8080 -v pg_sage_data:/var/lib/pg_sage -e SAGE_API_ADDR=0.0.0.0:8080 -e SAGE_DATABASE_URL="postgres://sage_agent:YOUR_PASSWORD@db.example.com:5432/mydb?sslmode=require" ghcr.io/jasonmassie01/pg_sage:latest
```

### Docker Desktop with PostgreSQL on this computer

Inside a container, localhost means the container itself. Allow the Docker connection
in PostgreSQL for the specific role and network if necessary.

<!-- test: docker-desktop -->
```bash
docker run -d --name pg_sage --restart unless-stopped -p 127.0.0.1:8080:8080 -v pg_sage_data:/var/lib/pg_sage -e SAGE_API_ADDR=0.0.0.0:8080 -e SAGE_DATABASE_URL="postgres://sage_agent:YOUR_PASSWORD@host.docker.internal:5432/mydb" ghcr.io/jasonmassie01/pg_sage:latest
```

### Docker on Linux with PostgreSQL on this computer

<!-- test: docker-linux-local -->
```bash
docker run -d --name pg_sage --restart unless-stopped --network host -v pg_sage_data:/var/lib/pg_sage -e SAGE_API_ADDR=127.0.0.1:8080 -e SAGE_DATABASE_URL="postgres://sage_agent:YOUR_PASSWORD@127.0.0.1:5432/mydb" ghcr.io/jasonmassie01/pg_sage:latest
```

### Linux or macOS without Docker

This example uses Linux on Intel or AMD. For Linux on Arm replace `linux_amd64` with
`linux_arm64`. For macOS use `darwin_arm64` on Apple silicon or `darwin_amd64` on Intel.

<!-- test: binary-unix -->
```bash
mkdir -p pg_sage && curl -fsSL https://github.com/jasonmassie01/pg_sage/releases/latest/download/pg_sage_linux_amd64.tar.gz | tar xz -C pg_sage
./pg_sage/pg_sage --pg-url "postgres://sage_agent:YOUR_PASSWORD@localhost:5432/mydb"
```

### Windows PowerShell without Docker

<!-- test: binary-windows -->
```powershell
Invoke-WebRequest https://github.com/jasonmassie01/pg_sage/releases/latest/download/pg_sage_windows_amd64.zip -OutFile pg_sage.zip
Expand-Archive pg_sage.zip -DestinationPath pg_sage
.\pg_sage\pg_sage.exe --pg-url "postgres://sage_agent:YOUR_PASSWORD@localhost:5432/mydb"
```

The standalone program runs until you close the window. For service installation see
[Deployment](deployment.md). Docker keeps local state in the named volume across restarts.
Back up the volume and the database before replacing a container.

## 3. Sign in

Open <http://localhost:8080>. For a remote server, first tunnel with
`ssh -L 8080:localhost:8080 that-machine`. Keep the first password private.
On a fresh installation, look for `INITIAL ADMIN PASSWORD` in the terminal or run
`docker logs pg_sage`. Sign in as `admin@pg-sage.local` and change the password.
A configured bootstrap account uses its own credentials.

## 4. Decide what pg_sage should handle

In **"Set up pg_sage"**, check the connection and review database access. Record who
handles backups, choose what pg_sage may do and test where to send urgent messages.
You can skip a choice and return later. AI is optional.

Start with **"Watch only"** while you learn what needs attention. Review the proposed
work in the Inbox before widening permission. [Grant more access](security.md#grant-more-access-after-setup)
only when needed. A new install defaults to observation in `trust.level`.

## 5. Find the first useful result

**"First look"** uses the catalog immediately. It can spot duplicate indexes and
tables of at least 100 MB with many dead tuples. History builds as the collector runs
at `collector.interval_seconds`. See [First look](findings.md#first-look) for the
evidence and limits of each check.

- If the connection fails, run [doctor](cli.md#check-the-installation-with-doctor).
- For more than one database, see [Fleet setup](fleet.md).
- MCP for coding agents uses **"Connect a coding agent"** in Agents. See the [MCP guide](mcp.md) to limit access.
- For an automated first check use `GET /api/v1/first-look` or the
  `pg_sage_first_look_findings` metric on the local metrics listener.
