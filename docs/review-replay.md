# Replay synthetic review responses

Use the optional Go benchmark to compare how two versions handle the same model outputs.
Each run uses eight synthetic PostgreSQL tasks. The comparison includes deterministic,
fixed-pack and adaptive review. It measures how the validator and report change when
the original model answers are held constant. It cannot tell you what a model would
answer after seeing different instructions or observations.

## Prerequisites

Use the repository Go toolchain and an isolated, disposable PostgreSQL 17 instance.
Set `SAGE_TEST_DATABASE_URL` to that test server. The test fixture creates and drops
databases. Keep recordings, logs and grading keys outside the source tree.
The optional build tag is `reviewbench`. Run the commands below from `sidecar`.

## Record once

Skip this step if you already have a complete recording. For a new recording, run
Ollama locally on `127.0.0.1:11677` with `llama3.1:8b`, tool support and enough context
for the benchmark. For the local comparison we used a 16,384-token context, one
parallel worker and disabled cloud processing. Check the model is actually loadable.
An installed tag can point to a missing model file.

```sh
unset REVIEWBENCH_REPLAY_DIR
export REVIEWBENCH_DIR="$(mktemp -d)"
go test -tags=reviewbench -count=1 -cover -v -timeout=40m \
  -run '^TestLocalReviewBenchmark$' ./internal/review/coordinator
```

The resulting directory contains 24 JSON files, one per task and mode. Each records
the fixture evidence, tool names, model responses, timings, usage and resulting advice.
No API keys or external provider accounts are needed. The original synthetic outputs
may include unsupported claims and instructions. Treat them as untrusted test data.

## Replay without inference

Set `REVIEWBENCH_REPLAY_DIR` to the absolute path of a trusted recording from the
preceding step. Set the output directory to a new, empty, absolute directory for
each run. An empty replay environment variable fails closed. With this variable
present the benchmark has no provider fallback.

```sh
export REVIEWBENCH_REPLAY_DIR="$REVIEWBENCH_DIR"
export REVIEWBENCH_DIR="$(mktemp -d)"
go test -tags=reviewbench -count=1 -cover -v -timeout=7m \
  -run '^Test(LocalReviewBenchmark|RecordedReviewer)' ./internal/review/coordinator
```

Repeat only the output-directory assignment and Go command in the second checkout.
Use the identical original recording as input. The harness must exist in both checkouts.
Compare each file by name and `source_sha256`, then inspect `analysis`, `decision`,
`pilot_status`, `waiting` and `ratio`. Database names are normalized. A run ID is local
to its disposable database. So are the pack hash, physical object IDs and pilot revision.
Use `source_pack` for the original digest. The outputs report zero provider calls.

Replay uses the original dated evidence window in a fresh database. It runs the
authorized local readers again. The two replayed hourly rows move to the latest
completed hours. The harness checks their spacing, remaining fixture facts,
candidate counts, budgets, waiting states, offered tool names and consumed turn count.
Tool descriptions, prompt wording, timestamps and local database identities can differ.
Responses are the recorded application-level tool results. A transport failure, missing
recording or diverging turn sequence fails the replay. Do not interpret recorded token
counts as new usage.

Check `matching_prompt_count` against `recorded_turns`. A mismatch means the original
answer was evaluated against a different request. A changed instruction, generator
rationale or telemetry timestamp can change the hash. Even a full match would only
establish request identity. Replay cannot predict how a model would answer today.

## Read the evidence

The fixed workload summary in this fixture has one aggregate per query. It cannot
supply a prior mean, a ratio, a plan change or before/after row and block counts.
Hourly rows in `facts.observations` are separate reference evidence for checking the
decision. They are never added to the fixed model input. The history reader compares
two adjacent completed hours for the same query. Both need a sampled pair, at least
ten calls and an intact statistics epoch. A single reading cannot establish a trend.

New captures include `shared_blks_read` and `temp_blks_written` for both intervals.
When the original recording omitted both counters throughout, `io_origin` is
`replay_only`. Those operands came from replay. The comparison still checks every
original field apart from wall-clock anchoring and verifies any previously reported
block contrast. A partial pair or a different counter fails replay. The rating utility
withholds any block comparison that lacks matching reference operands.

The synthetic index pack can describe an index that the disposable catalog does
not contain. If a draft conflicts with that pack, the packet includes a separate
hold notice. Check the catalog, index definitions and workload before considering
a change. The underlying proposal stays visible for independent assessment.

A successful replay can include a failed model assessment. Compare rejected entries,
dropped claims and retained advice. If the recording never exercised a changed rule,
unchanged outcomes are inconclusive. Use focused negative tests for that rule.

## Prepare independent ratings

Keep one complete replay directory per policy. From the repository root, run the
following on that directory. The destination must be new.

```sh
python scripts/reviewbench.py prepare "$REVIEWBENCH_DIR" /path/to/new-panel
```

Give each reviewer only their own A, B or C folder. Keep the assignment key private.
The packets separate the hourly comparison from index and vacuum evidence. Missing
history or an unmeasured comparison supplies no duration or ratio. A measured zero
remains numeric. The replay uses the recorded model responses with current reader
outputs. It does not measure fresh inference. The scorer leaves median review latency
null for these packets. After receiving all independent human ratings, run
`python scripts/reviewbench.py score /path/to/new-panel`. Do not fill missing ratings
with guesses or machine judgments.
