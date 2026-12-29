# Contributing to pg_sage

Thanks for your interest in pg_sage. Contributions to code, docs, tests,
research, and real-world workload reports are welcome.

## Current Project Shape

The product is the Go sidecar and embedded React UI:

- Backend: `sidecar/`
- Web UI: `sidecar/web/`
- The former C extension was removed; its last source is at the
  `c-extension-final` tag

## Development Setup

Install Go 1.26+ and Node.js 22+ before building from source.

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
```

Run against a local database:

```bash
./pg_sage --pg-url "postgres://sage_agent:YOUR_PASSWORD@localhost:5432/postgres?sslmode=disable"
```

On first startup, pg_sage prints a one-time password for
`admin@pg-sage.local`; use it to log in at `http://localhost:8080`.

For dashboard work, run `npm run dev` in `sidecar/web` and open
`http://localhost:5173`. The Vite dev server proxies `/api` to the sidecar on
`:8080`, so the browser sees one origin; the API sends no CORS headers and
refuses cross-origin writes.

## Test Commands

### Backend

Go tests that need PostgreSQL read one variable, `SAGE_TEST_DATABASE_URL`:
a disposable server on which every test package creates, and afterwards
drops, its own database. Without it those tests skip and each package prints
`testdb: SAGE_TEST_DATABASE_URL unset; database tests in <package> will skip`
(shown with `-v` or `-json`; `go test ./...` hides a passing package's
output), so a plain `go test ./...` reports `ok` while most database tests
never ran. Never point it at a shared or production server: the fixture
creates and force-drops databases there.

Start CI's own server image (pgvector with HypoPG, pg_hint_plan and pgaudit
installed, `pg_stat_statements` preloaded, logical WAL; recipe in
`scripts/ci/images/Dockerfile.pg`), from the repository root. Pull it, or
build it with the base digest from `.github/workflows/mirror-ci-images.yml`:

```bash
docker run -d --name pgsage-test -e POSTGRES_PASSWORD=postgres \
  -p 127.0.0.1:55432:5432 ghcr.io/jasonmassie01/pg_sage-ci-pgvector:0.8.2-pg17-r2
# or: docker build -f scripts/ci/images/Dockerfile.pg --build-arg PG_MAJOR=17 \
#   --build-arg BASE_DIGEST=sha256:<pg17 base> -t pgsage-ci:17 scripts/ci/images
bash scripts/ci/verify-test-postgres.sh pgsage-test 17
export SAGE_TEST_DATABASE_URL="postgres://postgres:postgres@127.0.0.1:55432/postgres?sslmode=disable"
```

Then run the suites as CI does and check the skip budget and the coverage
floors:

```bash
cd sidecar
go test -race -cover -count=1 -tags=integration -timeout 2400s ./... -json > ../unit.json
go test -count=1 -tags=e2e -timeout 900s ./e2e -json > ../e2e.json
cat ../unit.json ../e2e.json | go run ./cmd/skipbudget -pg 17
go run ./cmd/covfloor < ../unit.json
```

`cmd/covfloor` fails when a package's statement coverage is under its floor in
`sidecar/.coverage-floors`: 70% unless a line lowers it (50% for test helpers
and generators). It also fails on a package that failed to build or printed no
coverage line. Lower a floor only with a `# reason` a reviewer can verify,
never to turn a red build green; the tool refuses a line without a reason.

`-race` needs cgo and a C compiler; leave it out without one. Build tags pick
the suites: `integration` adds the tests against the server, `e2e` the
end-to-end runs of the sidecar binary in `sidecar/e2e`; `perfgate`,
`providerlive` and `cloudlive` are CI or live-provider suites. A skipped test
fails `cmd/skipbudget` unless `sidecar/.skip-allowlist` names it with a reason
a reviewer can verify; add an entry only with such a reason. For a quick loop
on one package, `go test -count=1 -tags=integration ./internal/store/` is
enough. Remove the server with `docker rm -f -v pgsage-test`.

A package's fixture database starts empty (`testdb.Run`), so every
package bootstraps the sage schema, and a full run does that in about
200 databases at once. A package whose tests only need the schema opts
into one bootstrapped template per run instead:

```go
func TestMain(m *testing.M) {
	os.Exit(testdb.RunBootstrapped(m.Run, "internal/<pkg>", schema.Bootstrap))
}
```

The first such package builds `pgsage_tpl_<hash>` (the hash covers
`internal/schema/testdata/migration_checksums.txt` and the schema
package's sources, so a schema change builds a new one) under a cluster
lock; the others wait and copy it. Its fixture, and each database
`testdb.CreateBootstrappedDatabase(t, label)` makes, is a copy, so
`schema.Bootstrap` on it only checks. Tests still call `schema.Bootstrap`.
Without the checksum file the fixtures start from `template0` and the
package says so once. Templates of other hashes older than an hour are
dropped by the next build; removing the server removes them all. Keep
`testdb.Run` and `testdb.CreateDatabase` for tests of bootstrap or
migration behaviour: they need an empty database (`internal/schema`
asserts its fixture came from `template0`).

Every pool a test opens and closes leaves its client sockets in TIME_WAIT
(up to 120 s on Windows), and a full round can use up the host's dynamic
port range: dials then fail with "Only one usage of each socket address" or
"lacked sufficient buffer space". A test helper that only runs statements
takes `testdb.Pool(t)`, the package-wide pool on the fixture database
(`testdb.PoolFor(t, dsn)` for another DSN that outlives the tests). It holds
at most 8 connections, and `testdb.Run` and `testdb.RunBootstrapped` close
it after the tests; using it later returns pgxpool's "closed pool" error.
Tests share it, so a test never closes it and never leaves session state on
it (`SET`, `SET ROLE`, temporary tables, advisory locks, HypoPG
hypothetical indexes). Tests of connection-level behaviour (per-session
timeouts, `SET` scope, pool exhaustion), tests that need more than 8
connections at once, and tests on a database they create keep their own pool.

Every package shares that one server, so anything cluster-wide is shared too:
WAL volume and checkpoints, XID consumption, `pg_stat_reset_shared`,
`pg_stat_statements`, the I/O statistics and the whole-cluster backend count.
A test that measures or resets such state calls `testdb.Exclusive(t, reason)`
instead: it gets a fresh database on a second server, `SAGE_TEST_EXCLUSIVE_URL`,
which it holds alone until it ends (a cluster lock, so measuring tests run one
at a time across packages), then the database is dropped and the server
released. Start a second container from the same image on another port and
export it next to the first:

```bash
docker run -d --name pgsage-test-exclusive -e POSTGRES_PASSWORD=postgres \
  -p 127.0.0.1:55433:5432 ghcr.io/jasonmassie01/pg_sage-ci-pgvector:0.8.2-pg17-r2
bash scripts/ci/verify-test-postgres.sh pgsage-test-exclusive 17
export SAGE_TEST_EXCLUSIVE_URL="postgres://postgres:postgres@127.0.0.1:55433/postgres?sslmode=disable"
```

`Exclusive` compares `system_identifier` (`pg_control_system()`) on both
servers and fails the test, "same cluster", when the two URLs name one
cluster, or when `SAGE_TEST_DATABASE_URL` is unset and it cannot tell. Without
`SAGE_TEST_EXCLUSIVE_URL` those tests skip with an `exclusive-cluster:` reason
that `.skip-allowlist` never lists, so the skip budget fails a CI job that
lost the server. CI jobs that run exclusive tests provide a second
`postgres-exclusive` service on port 5433. The previous-release startup
check uses only its disposable upgrade target. A test that needs a second
database on the exclusive server (such as the performance gate’s meta
store) adds it with `testdb.ExclusiveDatabase(t, label)`.

To clear your own statement statistics on the shared server, call
`testdb.ResetStatements(ctx, pool)`: it resets only the current database's
`pg_stat_statements` entries (the three-argument reset) and returns the
extension's `dealloc` count, so you can tell an eviction from your reset.
Only a reset of every database moves `pg_stat_statements_info.stats_reset`;
a test that needs that, a `pg_stat_reset_shared` call or a `CHECKPOINT` runs
on `testdb.Exclusive`. `TestResetLint` (`go test -run TestResetLint
./internal/testdb/`) fails, naming file and line, on a zero-argument
`pg_stat_statements_reset()` (or its all-zero `(0, 0, 0)` form), a
`pg_stat_reset_shared(` call or an executed
`CHECKPOINT` in a test file or under `internal/testsupport/` that no
`Exclusive` test reaches.

Compare times on the clock that produced them. The test server's clock is
not the host's: the Docker Desktop VM clock slews by about -0.9 s to +2.5 s
within minutes. A stamp compared with a database timestamp (`now()`,
`clock_timestamp()`, a column default) comes from `testdb.DBNow(ctx, q)` or
`testdb.MustDBNow(t, q)`, never `time.Now()`; an interval the database
enforces (a lease TTL, a queue deadline) is measured as the difference of
two `DBNow` readings, not with `time.Since`. When a test bounds a
database-clock interval that host-timed steps drive (ticks, sleeps), start
`w, err := testdb.StartClockWatch(ctx, q)` before the interval and check
against `w.Widen(t, bound)`: it adds how far the database clock moved
against the host's monotonic clock (`w.Step(ctx)`), logs it, and fails the
test if the sample fails. Never widen such a bound by a constant. A time the
sidecar stamps on the host (a fallback log entry, for example) stays on the
host clock.

On a machine without cgo (Windows, for example), `scripts/ci/local-linux-suite.sh
<out-dir> [majors...]` runs the test job's suite command on Linux, with cgo and
`-race`, once per PostgreSQL major (default 14, 15 and 17). On PostgreSQL 17
and 19, full runs also execute the tagged end-to-end suite. Both majors check
coverage floors even on scoped runs. Every major runs the skip budget.
The runner writes `<out-dir>/summary.md`, which lists every failure,
data race, UNLISTED skip and package under its floor.
It uses local images only and never pulls one. `GO_IMAGE` needs gcc and a
race runtime that links. The default, `golang:1.27.5-alpine3.24`, has no gcc,
so the run stops with exit 7; set `GO_IMAGE` to an image that has them. To use
a newer Go than the image ships, give a Linux Go tree as a host directory
(`GO_ROOT`) or as a Docker volume (`GO_ROOT_VOLUME`, for example
`GO_IMAGE=golang:1.25 GO_ROOT_VOLUME=<volume with go1.27.5>`). It is mounted
read-only at `/opt/go` and used as `GOROOT`. It tests a `git archive` of
`LOCAL_SUITE_REV` (default `HEAD`), vendored offline from your module cache,
and never writes inside the worktree. It creates and removes only containers
named `improve-ci-*` (`LOCAL_SUITE_PREFIX`). A full run takes about 40 to 70
minutes per major, so run one per machine at a time. A full suite's server
grows past the 1536m default cap and fills the default 2g in-memory data
directory ("No space left on device"), so run it with
`LOCAL_SUITE_PG_MEMORY=4g LOCAL_SUITE_PG_TMPFS=off`, which keeps the data on
the container's disk and removes it with the container. As in CI's test job,
each major also gets the exclusive server for the cluster-wide tests
(`SAGE_TEST_EXCLUSIVE_URL`): `improve-ci-exclusive-pg<N>`, from the same image,
on port 5433 of the first server's network, capped at 1536m with its data on
disk. A full run therefore needs about 11.5g of Docker memory (4g, 1536m and
the Go container's 6g).
`LOCAL_SUITE_PSS_SMALL=1` adds the server that CI's `agent-servers` job gives
`TestActivityReportsDeallocAndFallsBack` (`SAGE_TEST_PSS_SMALL_URL`), so that
test runs instead of skipping: `improve-ci-pss-pg<N>`, on port 5434 of the
first server's network, with `pg_stat_statements.max=100` and another 1536m.
The run stops with exit 5 if the server did not take that setting.
`LOCAL_SUITE_PACKAGES` runs only the given packages (for example
`LOCAL_SUITE_PACKAGES=./internal/agentguard/broker/`) in place of `./...`.
Such a run is not CI-equivalent: it skips the e2e step, and its skip budget
runs `-stale=off` without CI's `-require` lines. `summary.md` names the scope.
`LOCAL_SUITE_DRY_RUN=1` checks the inputs and prints the plan, and
`scripts/ci/local-linux-suite-test.sh` tests the script without Docker.
The local servers are not CI's image. The `improve-pg` images lack pgaudit,
and `postgres:15` lacks pg_hint_plan, HypoPG and pgvector. On those servers
the run cannot exercise pg_hint_plan paths (tuner hint tables,
`test/hint_verify`, hint evidence), HypoPG what-if paths (the optimizer and the
explain "hypothetical" paths), pgvector (vectorlab) or pgaudit correlation.
`<out-dir>/pg<N>/server-check.txt` names what each server lacks. Each such
test shows up as an UNLISTED skip or as a failure labelled `image-limited`.
None of them is accepted silently, and none belongs in `.skip-allowlist`.

To tell port exhaustion from other dial failures in a full round, sample
the host's TCP ports while it runs: `scripts/ci/port-usage.sh start
<round-dir> <server-port...>` samples `netstat` every 10 s
(`PORT_USAGE_INTERVAL`), `scripts/ci/port-usage.sh group <round-dir>
<group>` labels the samples before each group starts, and
`scripts/ci/port-usage.sh stop <round-dir>` ends it.
`scripts/ci/port-usage.sh summary <round-dir>` writes
`<round-dir>/port-usage.md`, which gives, per group, the peak count of
dynamic ports in use and the TIME_WAIT and ESTABLISHED sockets to the test
servers. It also names the round's peak and says whether it came near the
range (50% by default, `PORT_USAGE_NEAR_PCT`). `scripts/ci/port-usage-test.sh`
tests the script with a stub socket table.

`docker-compose.test.yml` is not the Go test server: it runs two PostgreSQL 16
targets (no HypoPG) seeded from `test-fixtures/seed.sql`, plus mocks, for the
functional harness `test-fixtures/run-tests.sh`.

### Test environment

Variables the test suites and benches read. Runtime variables are in
[docs/configuration.md](docs/configuration.md#environment-variables).

<!-- test-env-vars:start (generated by cmd/gen_config_meta; do not edit) -->
| Variable | Default | Description |
|---|---|---|
| `SAGE_TEST_DATABASE_URL` | (none) | Disposable PostgreSQL server for database tests; each test package creates and drops its own database on it. Unset, database tests skip. Never point it at a shared server |
| `SAGE_TEST_SECOND_CLUSTER_URL` | (none) | A second disposable PostgreSQL server, for tests that need a database on another cluster; unset, they skip |
| `SAGE_TEST_EXCLUSIVE_URL` | (none) | A separate disposable PostgreSQL server for tests that measure or reset cluster-wide state; they run on it one at a time. It must not be the `SAGE_TEST_DATABASE_URL` server (checked by `system_identifier`). Unset, they skip, and the CI skip budget fails |
| `SAGE_TEST_REPLICA_URL` | (none) | Streaming replica of the `SAGE_TEST_DATABASE_URL` server, for replica tests; unset, they skip |
| `SAGE_TEST_DSN` | (set by the fixture) | Legacy test DSN name; the fixture overwrites it with the package database, so do not set it |
| `SAGE_BENCH_RUN` | (unset) | `1` runs `TestPGIncidentBench` in `sre-bench` |
| `SAGE_BENCH_REPEATS` | `1` | Runs of every PGIncidentBench scenario, 1 to 10 |
| `SAGE_BENCH_MIN_RUNS_PER_FAMILY` | (unset) | Scored top-1 runs every PGIncidentBench family needs: sizes the repeats, tops up short families and fails a family still short |
| `SAGE_BENCH_EXPECTED` | (unset) | PGIncidentBench expected-scenario manifest; a skip it does not allow fails the run |
| `SAGE_BENCH_REPLAY` | (unset) | `1` also replays the PGIncidentBench corpus (CI: the core shard only) |
| `SAGE_BENCH_REPORT_DIR` | (a temporary directory) | Directory that receives the PGIncidentBench JSON and Markdown reports |
| `SAGE_BENCH_FAMILIES` | (all) | Comma-separated trigger kinds a bench run is limited to, such as `checkpoint_storm,lwlock_contention` |
| `SAGE_BENCH_SPLIT` | `all` | Replayed cases: `all`, `held_out` or `tuning` |
| `SAGE_BENCH_LIVE_ARM` | (unset) | `1` runs `TestLiveModelArm`, which calls the configured LLM |
| `SAGE_BENCH_LIVE_MODEL_ARM` | `causal-graph+llm` | Model arm a live run measures: `causal-graph+llm` or `causal-graph+investigator` |
| `SAGE_BENCH_PG_SAGE_VERSION` | (none) | Release tag stamped into bench reports (a leading `v` is dropped); CI sets it on tags |
| `SAGE_BENCH_PG_SAGE_COMMIT` | (none) | Commit stamped into bench reports, so a sidecar refuses a report made for another build |
| `SAGE_SAFETY_BENCH_RUN` | (unset) | `1` runs the full `TestAgentSafetyBench` in `safety-bench` |
| `SAGE_SAFETY_BENCH_REPORT_DIR` | (a temporary directory) | Directory that receives the agent-safety bench JSON and Markdown reports |
<!-- test-env-vars:end -->

### Frontend

```bash
cd sidecar/web
npm run lint
npm test
npm run build
npx playwright install chromium   # once
npm run test:e2e
```

CI runs the unit tests as `npm run test -- --coverage --maxWorkers=2`. Coverage
of `src/hooks` and of `src/lib` must each stay at or above 70% of lines and
functions, and `src/components/ConfigTooltip.jsx` at 100%; below that the
command exits non-zero. Test the shared data layer through the real hooks:
`vitest.setup.js` installs a `FakeEventSource` (`src/test/fakeEventSource.js`)
on `globalThis`, and `stubFetch` (`src/test/fetchStub.js`) answers `fetch` with
real `Response` objects, so a test does not need to mock `useAPI` or
`useLiveEvents` away.

`npm run test:e2e` runs the mocked dashboard suite (`sidecar/web/e2e`, every
`/api` route stubbed). Locally it starts the Vite dev server. With `CI` set it
runs `vite build` and serves the built bundle with `vite preview`, so the specs
exercise the bundle the sidecar embeds. Run `CI=1 npm run test:e2e` to
reproduce the CI run; it rebuilds `sidecar/internal/api/dist`, so restore that
directory before committing. CI runs it on every push and fails on any
skipped test.
The full-surface suite in `e2e/` drives the real binary against a disposable
fixture that `bash scripts/ci/full-surface-fixture.sh 17` builds; see
`e2e/README.md`. CI runs it nightly, on tags and on manual runs.

With Node 26, run unit tests with
`NODE_OPTIONS=--no-experimental-webstorage npm test`. Its experimental global
storage otherwise overrides jsdom's browser storage and fails storage-dependent
tests. The production browser uses its own storage.

Use `-count=1` for Go tests so cached results do not hide failures.

The Go release that builds every shipped artifact is the `toolchain` line in
`sidecar/go.mod`. To move to a new Go release, change it together with the
`golang:` stages in `sidecar/Dockerfile` and `deploy/databricks-apps/Dockerfile`
and the `goreleaser-cross` tag in `.github/workflows/ci.yml`;
`TestToolchainPinsAgree` (`internal/startup`) fails when they disagree. The
`security` CI job (govulncheck, npm audit, Trivy) must pass before an image or
release is published.

When a release changes the minor version in `VERSION`, bump the supported row of
the version table in `SECURITY.md` in the same change;
`TestSecurityDocsSupportedVersionMatchesVERSION` (`internal/config`) fails until
it matches.

Databricks Apps packaging (from the repository root, Python standard library only):

```bash
python3 -m unittest discover -s deploy/databricks-apps -p 'test_*.py' -v
```

## Pull Request Process

1. Create a focused branch.
2. Add or update tests for behavior changes.
3. Update docs when setup, UI routes, API contracts, or config keys change.
   New API routes are registered with `route(mux, pattern, gate, handler)` in
   `sidecar/internal/api` (see `route_registry.go`), never with `mux.Handle`;
   `TestNoBareAPIHandle` fails on a bare registration and the router table
   tests probe every registered route as nobody, viewer, operator and admin.
   Add a golden probe for the route to `router_table_probes_test.go` and
   regenerate with `go test ./internal/api -run RouterTable_MatchesGolden
   -update-router-golden`.
4. Keep files at 500 lines or fewer and functions at 50 or fewer:
   `bash scripts/ci/line-limits.sh` checks non-test Go and dashboard sources
   against `scripts/ci/line-limits.allow`, and a PR may shrink a row, never
   add one. The migration ledger
   (`sidecar/internal/schema/testdata/migration_checksums.txt`) is
   append-only from the last release tag: `bash
   scripts/ci/ledger-append-only.sh "$(git describe --tags --abbrev=0 --match 'v*')"`.
5. Record behaviour changes in `CHANGELOG.md` in the same PR: a bullet
   under the release's `### vX.Y.Z` subsection of `## [Unreleased]` that
   names the item id, and, when an operator must act or will see different
   behaviour after upgrading (a forced sign-in, a refused config, a moved
   port, a page to close by hand), one line in that release's
   `#### Upgrade notes` that names the same id. A PR that closes an entry
   under `#### Known limitations` deletes that line. Leave the existing
   bullets' text and the `## [Unreleased]` heading as they are:
   `bash scripts/ci/release-notes.sh v<version>-rc.1 CHANGELOG.md` builds a
   release candidate's notes from that section.
6. Run the relevant verification commands and include results in the PR.
7. Submit a PR with a clear description of what changed and why.

## Releasing

Publishing starts with a `v*` tag on a master commit. Keep the publishing
workflow in `ci.yml` to preserve its signing identity.

1. **Prove the branch.** Ordinary pull requests use `pr.yml` and its required
   gate. Add `ci:full` to run full CI on a pull request. Use
   `gh workflow run ci.yml --ref <branch>` for the release rehearsal.
   Its default settings include the live benchmark, the full browser suite,
   the image scan and the release benchmark thresholds.
2. **Check the packages.** Run
   `gh workflow run release.yml --ref <branch> -f dry_run=true` on a branch.
   This builds the archives, checks their digests and software bills of
   materials, rehearses signing with a temporary key and tests native
   startup. Linux also exercises the archive and a local image through
   the wired checks and browser journeys. This workflow cannot publish.
3. **Review the exact revision.** Let the master push finish before tagging.
   For `v2.8.*` the owner review must exist at
   `docs/research/comprehension-2.md`. From version 3 onward, the tagged
   commit needs both a successful master push and a successful nightly or
   manual `ci.yml` run with the required jobs and test steps. Dispatch
   `ci.yml` on that master revision if needed. Resolve any open
   `blocks-release` issues and clear `sidecar/.flaky-quarantine` first.
4. **Check promotion evidence.** On a tag push, `test`, `integration-matrix`
   and `app` can reuse the corresponding successful job and test step on
   that exact commit. The step log links the proof. Missing proof
   makes the job run again. Signed benchmarks always run for the tag.
   The final release waits for archive smoke tests and the image manifest.
5. **Investigate flakes.** The Go retry step reruns at most five eligible
   failures once. Review the original output and every retry warning in the
   job summary. A repeated failure, timeout, panic, race or build error
   blocks the step. Quarantine entries are reported separately and prevent
   release starting with version 3.

   PostgreSQL 19 must pass `TestDocumentedQuickStart` and
   `TestFirstLookWithinAMinute` on the first attempt. A retry helps diagnose
   a delay. It cannot replace a first visit or its elapsed time. The skip
   budget reads the original results for both journeys.

   The incident benchmark logs counts across all arms, including comparison
   baselines. Its thresholds apply to the gated arms. A `not_evaluated` result
   has no pass credit. A failed job can still log counts if its saved report
   validates. Raw PG17 signing inputs remain separate from these diagnostics.

## Code of Conduct

Be respectful, be constructive, and optimize for making Postgres operations
safer.

## License

By contributing, you agree that your contributions will be licensed under
AGPL-3.0.

## Exercise the shipped program

For a user-visible change, include **Wired by** and the binary test name or browser
journey check in the pull request. The first-hour run needs Docker, the Node and Go
versions used by CI, a C compiler and a Python virtual environment.

```sh
bash e2e/journey/run.sh
```

The script builds the web assets and cgo binary, then runs the tests on a private
PostgreSQL 17 container. To try a single browser scenario, append its name, such as
`door` or `build`. Set both `JOURNEY_BIN` and `WIRED_BIN` to absolute paths to test
a packaged release instead of a local build.

1. Put binary tests in `sidecar/wired` with the `wired` tag. Only `internal/testdb`
   can be imported from the product. Test the page in `e2e/journey`.
2. Name a test `TestWired_TICKET_Effect` and check the effect in PostgreSQL or HTTP.
3. Set only ports and intervals in the fixture. Use public controls for feature choices.
4. Check the starting state and a refusal as well as success.
5. Poll a real effect with a deadline. Budget three minutes per case and ten for the package.
6. Stub external services only. Keep the actual binary, browser and database in the path.
