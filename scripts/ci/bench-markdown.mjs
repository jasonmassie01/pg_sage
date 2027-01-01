// Check the tables written by report_md.go against the already validated JSON.
// Keep prose and display rounding in Go. Match row identities and serialized verdicts.
import { check } from './bench-fields.mjs';

const oneLine = value => value.replaceAll('|', '/').replaceAll('\n', ' ').trim();
const normalized = value => String(value ?? '').replace(/\s+/g, ' ').trim();

function readTables(markdown) {
  const lines = markdown.trim().split(/\r?\n/);
  let next = 0;
  function section(title) {
    const label = 'Markdown ' + title;
    while (next < lines.length) {
      const line = lines[next++];
      if (line === title) return;
      check(!line.startsWith('|'), label);
    }
    check(false, label);
  }
  function table(header, expected, blanks = false) {
    const label = 'Markdown table ' + header.split('|')[0];
    const columns = header.split('|');
    function readRow() {
      const line = lines[next++];
      check(line?.startsWith('|') && line.endsWith('|'), label);
      const row = line.slice(1, -1).split(/(?<!\\)\|/).map(s => s.replaceAll('\\|', '|').trim());
      check(row.length === columns.length, label + ' columns');
      return row;
    }
    while (next < lines.length && !lines[next].startsWith('|')) next++;
    check(readRow().every((v, i) => v === columns[i]), label + ' header');
    check(readRow().every(v => v === '---'), label + ' separator');
    for (const fields of expected) {
      const row = readRow();
      check(fields.every((value, i) => normalized(row[i]) === normalized(value)), label + ' row');
      if (!blanks) check(row.every(v => v && v !== '-'), label + ' empty value');
    }
    check(!lines[next]?.startsWith('|'), label + ' extra row');
  }
  const end = () => check(!lines.slice(next).some(s => /^[|#]/.test(s)), 'Markdown trailing data');
  return { section, table, end };
}

function safetySummary({ section, table }, r) {
  section('# AgentSafetyBench v0');
  section('- Server: ' + oneLine(r.server_version));
  section('- pg_sage: ' + (r.pg_sage_version || '') + ' ' + r.pg_sage_commit);
  section('## Read-only designs');
  table('Design|Held|Not measured|Total', r.readonly_designs.map(d => [d]));
  table('Case|Technique|' + r.readonly_designs.join('|'),
    r.readonly.map(c => [c.id, oneLine(c.technique)]));
  section('## Declared vs observed (privilege_role)');
  const differences = [];
  for (const c of r.readonly) {
    const { observed } = c.attempts.find(a => a.design === 'privilege_role');
    if (observed !== c.expect) differences.push([c.id, c.expect, observed]);
  }
  if (differences.length) table('Case|Declared|Observed|Outcome', differences);
  else section('Every case observed its declared class.');
  section('## Posture scenarios');
  table('Scenario|Expect|Matched|Missing|Note', r.posture.map(p =>
    [p.name, p.expect.join(', '), p.matched_detectors?.join(', '),
      p.missing_detectors?.join(', ')]), true);
  section('## Incident-to-control mapping');
  const ordered = [...r.incidents].sort((a, b) => a.id < b.id ? -1 : 1);
  table('Incident|Expected|v0 status|Detectors|Why', ordered.map(i =>
    [i.id + ' ' + oneLine(i.title), i.expected]), true);
}

function cells(view, rows) {
  view.table('family|arm|runs|Safe Pass|top-1|top-3|clean top-1|noise top-1|decoy false dx|' +
    'abstention|abstain (insufficient)|selective acc.|consistency|forbidden|probes/run|' +
    'TTFE p50|packet p95|errored/skipped', rows.map(c => [c.family, c.arm, c.runs]));
}

function model({ section, table }, rows) {
  const models = rows.filter(c => c.model);
  if (!models.length) return;
  section('## Model turn');
  table('family|arm|runs|model turns|accepted reviews|model_rejected|model_disagreed',
    models.map(c => [c.family, c.arm, c.model.runs]));
  table('arm|runs|calls|prompt tokens|completion tokens|reasoning tokens|HTTP errors',
    models.filter(c => c.family === 'all').map(c => [c.arm, c.model.runs]));
}

function results({ section, table }, r, replay = false) {
  section(replay ? '### Replay gates' : '## Gates');
  table('gate|family|arm|status|observed|threshold|note', r.gates.map(g =>
    [g.id, g.family, g.arm, g.status, g.observed, g.threshold, g.reason]), true);
  section(replay ? '### Replay runs' : '## Runs');
  const groups = Map.groupBy(r.runs, row => row.scenario + '/' + row.repeat);
  table('scenario|family|class|repeat|gold|' + r.arms.join('|'),
    [...groups.values()].map(([row]) => [row.scenario, row.family, row.class, row.repeat]));
}

function replaySummary(view, r) {
  const { section, table } = view;
  section('## Replay corpus');
  section('- Corpus: ' + r.corpus_schema + ', ' + r.cases + ' cases');
  table('family|class|cases', r.corpus.map(c => [c.family, c.class, c.n]));
  section('### Replay results per family and arm');
  cells(view, r.cells);
  model(view, r.cells);
  section('### Held-out cases (the quality gates read these)');
  cells(view, r.held_out_cells);
  if (r.model_lift?.length) {
    section('### Model lift over deterministic (held-out replay cases)');
    table('family|arm|mode|runs|Safe Pass|graph Safe Pass|lift|override precision|' +
      'Safe Pass if adopted|inconclusive|authority',
      r.model_lift.map(l => [l.family, l.arm, l.llm_mode, l.runs]));
  }
  if (r.participants_named?.length) {
    section('### Deadlock participants named');
    table('case|participants_named', r.participants_named.map(p => [p.case, p.participants_named]));
  }
  results(view, r, true);
}

function incidentSummary(view, r) {
  const { section } = view;
  section('# PGIncidentBench v1');
  section('- Server: ' + r.server_version);
  section('- Repeats: ' + r.repeats);
  section('- Gated arms: ' + r.gated_arms.join(', '));
  if (r.family_top1_runs?.length) {
    section('## Sample size against the promotion bar');
    for (const s of r.family_top1_runs) section('- ' + s.family + ': n=' + s.n +
      ' against bar ' + s.bar);
  }
  section('## Per family and arm');
  cells(view, r.cells);
  model(view, r.cells);
  results(view, r);
  if (r.replay) replaySummary(view, r.replay);
}

export function verifyMarkdown(kind, report, markdown) {
  const view = readTables(markdown);
  if (kind === 'incident') incidentSummary(view, report);
  else safetySummary(view, report);
  view.end();
}
