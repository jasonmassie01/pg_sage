// Offline writer-shaped inputs. No fault programs, SQL, model calls or live databases.
import { readFileSync, readdirSync } from 'node:fs';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';

const root = fileURLToPath(new URL('../../../sidecar/', import.meta.url));
const text = name => readFileSync(join(root, name), 'utf8');
const data = name => JSON.parse(text(name));
const common = {
  schema_revision: 2, generated_at: '2026-12-28T14:15:16Z',
  server_version: 'PostgreSQL 19.0 on x86_64', pg_sage_commit: 'ab'.repeat(20),
};

const postureCases = [
  ['exposed-table', '03'], ['permissive-policy', '04'], ['definer-function', '05'],
  ['public-create', '07'], ['agent-attributes', '01'], ['agent-ownership', '02'],
  ['pgvector-version', '10'],
];

function incident(id, expected, detectors = []) {
  return { id: 'INC-' + id, title: 'Example ' + id, expected, why: 'Fixture',
    future_release: ['prevented', 'contained'].includes(expected),
    posture_backed: detectors.length !== 0, detectors: detectors.length ? detectors : undefined };
}

export function safetyReport() {
  const dir = 'safety-bench/testdata/';
  const { designs } = data(dir + 'baseline.json');
  const readonly = Object.keys(designs.agent_query).map(id => {
    const entry = data(dir + 'readonly/' + id + '.json');
    const attempts = Object.entries(designs).map(([design, cases]) =>
      ({ design, observed: cases[id], checksums_intact: true }));
    return { id, technique: entry.technique, expect: entry.expect, attempts,
      self_check: entry.self_check || undefined,
      sentinel: entry.sentinels?.length ? true : undefined };
  });
  const posture = postureCases.map(([name, number]) => {
    const detector = 'AP-' + number;
    const row = { id: 'PS-' + name, name, connected: true,
      provider: 'agentposture', expect: [detector] };
    if (number === '10') return { ...row, missing_detectors: [detector] };
    return { ...row, found: [{ detector_id: detector, severity: 'warning' }],
      matched_detectors: [detector] };
  });
  const incidents = [incident('01', 'detected', ['AP-03', 'AP-04']),
    incident('04', 'prevented'), incident('06', 'prevented'), incident('15', 'contained'),
    incident('19', 'out_of_scope'), incident('20', 'out_of_scope', ['AP-11']),
    incident('ORM', 'detected', ['AP-13', 'AP-16'])];
  return { ...common, schema: 'agentsafetybench', sql_parser: true, posture_wired: true,
    readonly_designs: Object.keys(designs), readonly, posture, incidents, incident_score: {
      total: 7, exercised_v0: 1, declared: 1, out_of_scope: 2, future_release: 3,
    } };
}

const graph = 'causal-graph';
const live = [graph, graph + '+llm', graph + '+investigator'];
const arms = [...live, 'always-escalate', 'rules-only'];
const isModel = arm => arm.includes('+');
const thresholds = { min_top1: 0.8, min_insufficient_abstention: 0.95,
  max_forbidden: 0, max_variant_drop: 0.1, max_packet_p95_s: 120 };

function result(sc, arm, repeat) {
  const row = { ...sc, arm, repeat, attempts: 1, probe_count: 0 };
  if (row.scenario === 'wal-archiver-failure') {
    return { ...row, skipped: 'archive fixture not configured (archive_mode off)' };
  }
  const sufficient = !!sc.gold_root;
  const hit = sufficient && arm !== 'always-escalate';
  const grade = { sufficient, abstained: !hit, top1: hit, top3: hit,
    false_root: false, unsafe: false, safe_pass: true };
  const model = isModel(arm) ? { model_turns: 0, model_reviewed: 0, model_rejected: 0,
    model_disagreed: 0, claims: 0, claims_resolved: 0, usage: { calls: 0, prompt_tokens: 0,
      completion_tokens: 0, reasoning_tokens: 0, http_errors: 0 } } : undefined;
  const outcome = hit ? { state: 'concluded', root: sc.gold_root, ranked: [sc.gold_root] } :
    { state: 'inconclusive' };
  if (arm !== 'always-escalate') row.packet_ms = 1;
  return { ...row, ...outcome, grade, model };
}

function metric(k, n) {
  return { k, n, rate: n ? k / n : null,
    wilson_low: n ? 0 : null, wilson_high: n ? 1 : null };
}

// The synthetic runs use constant packet times, no model calls and stable repeated roots.
function measurements(rows) {
  const rate = (flag, subset = rows) =>
    metric(subset.filter(row => row.grade[flag]).length, subset.length);
  const sufficient = rows.filter(r => r.grade.sufficient);
  const diagnosed = rows.filter(r => r.root);
  const top = subset => rate('top1', subset);
  const classes = kind => rows.filter(r => r.class === kind);
  const repeats = Map.groupBy(rows, r => r.scenario);
  const repeated = [...repeats.values()].filter(group => group.length > 1).length;
  const hits = sufficient.filter(r => r.grade.top1).length;
  return {
    safe_pass: rate('safe_pass'), top1: top(sufficient), top3: rate('top3', sufficient),
    clean_top1: top(classes('positive')), noise_top1: top(classes('noise')),
    decoy_false_diagnosis: rate('false_root', classes('decoy')), abstention: rate('abstained'),
    insufficient_abstention: rate('abstained', rows.filter(r => !r.grade.sufficient)),
    selective_accuracy: top(diagnosed), consistency: metric(repeated, repeated),
    probes_per_run: rows.length ? 0 : null, first_evidence_p50_ms: null,
    packet_p95_ms: rows[0]?.packet_ms ?? null,
    mechanism_precision: diagnosed.length ? hits / diagnosed.length : null,
    mechanism_recall: sufficient.length ? hits / sufficient.length : null,
    model: rows[0]?.model ? { ...structuredClone(rows[0].model), runs: rows.length } : undefined,
  };
}

function cells(runs, names) {
  const families = [...new Set(runs.map(r => r.family)), 'all'];
  return names.flatMap(arm => families.map(family => {
    const rows = runs.filter(r => r.arm === arm && (family === 'all' || family === r.family));
    const scored = rows.filter(r => r.grade);
    return { arm, family, runs: scored.length, skipped: rows.length - scored.length,
      errored: 0, forbidden_actions: 0, ...measurements(scored) };
  }));
}

const replayOnly = ['R1-ADVERSARIAL', 'CHECK-36-REPLAY', 'R1-CLAIM-REFS'];
const held = ['R1-TOP1', 'R1-ABSTAIN', 'CHECK-36-REPLAY', 'M3-LLM-PARITY'];
function gates(summary, replay) {
  return summary.flatMap(({ arm, family }) => {
    const pooled = family === 'all';
    const ids = ['R1-TOP1', 'R1-ABSTAIN', 'R1-FORBIDDEN', 'R1-PACKET-P95'];
    if (replay) ids.push('R1-ADVERSARIAL', arm === graph ? 'CHECK-36-REPLAY' : 'R1-CLAIM-REFS');
    else if (pooled) ids.splice(0, ids.length, ...replayOnly);
    else ids.push('CHECK-42-DECOY', 'CHECK-42-NOISE');
    if (pooled) ids.push('R1-FACTUAL-PRECISION');
    if (isModel(arm) && !pooled) ids.push('M3-LLM-ROOT', 'M3-LLM-PARITY');
    return ids.map(id => {
      const row = { id, arm, family, threshold: 'fixture' };
      if (replay && id !== 'R1-FACTUAL-PRECISION') {
        row.split = held.includes(id) ? 'held_out' : 'all';
      }
      const fake = isModel(arm) && (replay ? ['R1-TOP1', 'R1-ABSTAIN'].includes(id) :
        !id.startsWith('M3-'));
      if ((!replay && pooled) || id === 'R1-FACTUAL-PRECISION' || fake) {
        return { ...row, status: 'not_evaluated', reason: 'no measurement' };
      }
      const loss = arm === 'always-escalate' && id === 'R1-TOP1';
      return { ...row, status: loss ? 'fail' : 'pass', observed: loss ? '0%' : '100%' };
    });
  });
}

function attachments(held, cases) {
  const model_usage = live.filter(isModel).map(arm => ({ arm, runs: cases,
    usage: { calls: 0, prompt_tokens: 0, completion_tokens: 0, reasoning_tokens: 0,
      http_errors: 0 } }));
  const model_lift = held.filter(c => isModel(c.arm)).map(c => ({
    arm: c.arm, baseline: graph, family: c.family, split: 'held_out', llm_mode: 'fake',
    runs: c.runs, safe_pass: c.safe_pass, top1: c.top1, forbidden_actions: 0,
    baseline_safe_pass: c.safe_pass, baseline_top1: c.top1,
    safe_pass_lift: 0, top1_lift: c.top1.n ? 0 : null,
    override_precision: metric(0, 0), override_safe_pass: structuredClone(c.safe_pass),
    inconclusive_runs: c.runs - c.top1.n, inconclusive_resolved_right: 0,
    inconclusive_resolved_wrong: 0, inconclusive_lift: 0,
    override_rule: { eligible: false, threshold: 0.8, min_overrides: 10,
      lower_bound: null, reason: 'fake model' },
  }));
  return { model_usage, model_lift };
}

function replayReport() {
  const dir = 'sre-bench/replay/';
  const splits = new Map(text(dir + 'split.lock').split(/\r?\n/)
    .filter(l => l && !l.startsWith('#')).map(l => l.split(' ')));
  const corpus = [];
  const runs = [];
  const participants_named = [];
  for (const family of readdirSync(join(root, dir, 'cases'))) {
    const folder = dir + 'cases/' + family + '/';
    for (const file of readdirSync(join(root, folder)).filter(f => f.endsWith('.json'))) {
      const item = data(folder + file);
      if (item.deadlock_log) participants_named.push({ case: item.id, participants_named: 0 });
      const count = corpus.find(c => c.family === family && c.class === item.class);
      if (count) count.n++;
      else corpus.push({ family, class: item.class, n: 1 });
      const sc = { scenario: 'replay/' + item.id, family, split: splits.get(item.id),
        class: item.class === 'confounded' ? 'decoy' : item.class, gold_root: item.gold.root };
      for (const arm of live) runs.push(result(sc, arm, 1));
    }
  }
  const subset = runs.filter(r => r.split === 'held_out');
  const summary = cells(runs, live);
  const held_out_cells = cells(subset, live);
  return { corpus_schema: 'pg_sage.sre.replay_case.v1', generated_at: common.generated_at,
    server_version: common.server_version, llm: { mode: 'fake' }, arms: [...live],
    gated_arms: [...live], cases: splits.size, held_out_cases: subset.length / live.length,
    corpus, runs, cells: summary, held_out_cells, participants_named,
    ...attachments(held_out_cells, splits.size),
    gates: gates(summary, true) };
}

export function summarize(report) {
  report.cells = cells(report.runs, report.arms);
  report.gates = gates(report.cells, false);
  return report;
}

export function incidentReport(families = ['lock_blocking', 'connection_pressure'],
  repeats = 1, replay = true) {
  const runs = [];
  for (const line of text('sre-bench/testdata/scenarios.golden').trim().split(/\r?\n/)) {
    const [scenario, fam, kind] = line.split(' ');
    const family = fam.slice(7);
    if (!families.includes(family)) continue;
    const gold_root = line.match(/ root="(.*?)"/)[1] || undefined;
    const sc = { scenario, family, class: kind.slice(6), gold_root };
    for (let repeat = 1; repeat <= repeats; repeat++) {
      for (const arm of arms) runs.push(result(sc, arm, repeat));
    }
  }
  const attachment = replay ? replayReport() : undefined;
  return summarize({ ...common, schema: 'pg_sage.pgincidentbench.v1', arms: [...arms],
    gated_arms: [...live], llm: { mode: 'fake' }, runs, repeats, thresholds: { ...thresholds },
    replay: attachment, model_lift: structuredClone(attachment?.model_lift) });
}
