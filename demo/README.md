# Try pg_sage on a local shop

Run this from the repository root with Docker Compose. The first start seeds a
disposable PostgreSQL 17 shop. Only the web page is published, on your own computer.
The database uses a separate monitor login. The demo makes no model calls.

```sh
docker compose -f demo/compose.yml up -d --wait
docker compose -f demo/compose.yml logs pg_sage
```

Open <http://127.0.0.1:8080>. Use `admin@pg-sage.local` and the private first
password in the startup output. Change it before continuing. Keep those logs private.
For an unpublished candidate, build the image from this checkout first and set
`DEMO_IMAGE=pg-sage-shop:local` in your shell before running Compose.

```sh
docker build -t pg-sage-shop:local sidecar
```

1. Start with monitoring. Look for the ticket counter nearing its limit. When it
   runs out, new tickets cannot be saved. Open the suggested steps.
2. The missing index on `order_items.order_id` needs permission. To try it,
   open the access instructions in setup. Read the SQL and paste it **only**
   into the disposable shop console below. Exit with `\q` and check access again.

   ```sh
   docker compose -f demo/compose.yml exec shop psql -U postgres -d shop
   ```

3. Choose the permission that asks before changing anything. Review the index,
   expected effect and undo. Approve it and follow the result in Changes.
   Inspect the index with `\d public.order_items` in the same console.
4. To try a connection outage, stop the shop service in Compose, then start it again.
   Check how the page describes what pg_sage could verify while it was offline.

To remove this demo, including its database and login, run

```sh
docker compose -f demo/compose.yml down -v
```

## Older load generator

The separate scripts below are for the earlier local load experiment.
They are not required for this demo.

Local demo assets for showing the v1 autonomous DBA workflow.

### Quick Demo

```bash
cd demo
./run-live.sh
```

The script starts PostgreSQL on `localhost:5433`, builds the embedded web UI
and sidecar binary, and starts pg_sage on:

| Service | URL |
|---|---|
| Dashboard/API | `http://localhost:8080` |
| Prometheus metrics | `http://localhost:8187/metrics` |
| PostgreSQL demo target | `localhost:5433/sage_demo` |

On first start, copy the one-time `INITIAL ADMIN PASSWORD` from the sidecar
stderr and log in as `admin@pg-sage.local`.

`SAGE_GEMINI_API_KEY` is optional. If set, the LLM-backed advisor and optimizer
paths can run; deterministic rules, Cases, Actions, Fleet, Settings, and Shadow
Mode work without it.

## What To Show

1. **Overview** -- fleet health, database tile, Provider Readiness.
2. **Cases** -- ranked DBA cases from findings and action state.
3. **Actions** -- pending approval and executed action history.
4. **Settings** -- emergency controls and Shadow Mode (shadow decisions per class).
5. **API** -- authenticated `/api/v1/cases`, `/api/v1/actions/pending`, and
   `/api/v1/shadow-decisions`.
6. **Metrics** -- Prometheus `/metrics`.

## API Example

```bash
curl -c cookies.txt -H 'Content-Type: application/json' \
  -X POST http://localhost:8080/api/v1/auth/login \
  --data '{"email":"admin@pg-sage.local","password":"INITIAL_PASSWORD"}'

curl -b cookies.txt http://localhost:8080/api/v1/cases
curl -b cookies.txt http://localhost:8080/api/v1/shadow-decisions
```

## Recording

The older `demo.sh` asciinema script is kept as a recording helper, but the
product walkthrough source of truth is now [WALKTHROUGH.md](WALKTHROUGH.md).
Prefer `run-live.sh` for live verification.
