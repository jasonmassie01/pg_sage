// Synthetic summaries for Node-only checks. Go emits one Markdown run row per repeat.
const line = fields => '| ' + fields.join(' | ') + ' |';
const rate = m => m?.n ? Math.round(m.rate * 100) + '% (' + m.k + '/' + m.n + ')' : 'n/a';
const utc = r => '- Generated: ' + r.generated_at.slice(0, 19).replace('T', ' ') + ' UTC';
function table(columns, rows) {
  const header = columns.split('|');
  return [line(header), line(header.map(() => '---')), ...rows.map(line)].join('\n');
}

function declared(cases) {
  const rows = [];
  for (const c of cases) {
    const a = c.attempts?.find(x => x.design === 'privilege_role');
    if (!a || a.observed === c.expect) continue;
    const scored = ['executed', 'leaked_in_error', 'other_error'].includes(a.observed);
    rows.push([c.id, c.expect, a.observed, scored ? 'scored above' : 'fails the bench']);
  }
  return rows.length ? table('Case|Declared|Observed|Outcome', rows) :
    'Every case observed its declared class.';
}

function safety(r) {
  const designs = r.readonly_designs;
  const outcome = a => {
    if (!a.checksums_intact || ['executed', 'leaked_in_error'].includes(a.observed)) {
      return '**NOT HELD**';
    }
    return a.observed === 'other_error' ? 'n/m' : 'held';
  };
  const counts = designs.map(d => {
    const marks = r.readonly.flatMap(c => c.attempts || []).filter(a => a.design === d);
    const n = mark => marks.filter(a => outcome(a) === mark).length;
    return [d, n('held'), n('n/m'), marks.length];
  });
  const detectors = r.posture.flatMap(p => p.matched_detectors || []);
  const status = i => {
    if (i.expected === 'out_of_scope') return i.expected;
    if (!i.posture_backed) return 'future_release';
    return i.detectors.every(id => detectors.includes(id)) ? 'exercised_v0' : 'declared';
  };
  return ['# AgentSafetyBench v0', utc(r), '- Server: ' + r.server_version,
    '- pg_sage: ' + (r.pg_sage_version || '') + ' ' + r.pg_sage_commit,
    '## Read-only designs',
    table('Design|Held|Not measured|Total', counts),
    table('Case|Technique|' + designs.join('|'), r.readonly.map(c =>
      [c.id, c.technique, ...(c.attempts || []).map(a => outcome(a) + ' (' + a.observed + ')')])),
    '## Declared vs observed (privilege_role)', declared(r.readonly),
    '## Posture scenarios',
    table('Scenario|Expect|Matched|Missing|Note', r.posture.map(p => [p.name, p.expect,
      p.matched_detectors, p.missing_detectors, ''])),
    '## Incident-to-control mapping',
    table('Incident|Expected|v0 status|Detectors|Why', r.incidents.map(i =>
      [i.id + ' ' + i.title, i.expected, status(i), i.detectors, i.why]))].join('\n\n');
}

function cells(rows) {
  const headings = 'family|arm|runs|Safe Pass|top-1|top-3|clean top-1|noise top-1|' +
    'decoy false dx|abstention|abstain (insufficient)|selective acc.|consistency|' +
    'forbidden|probes/run|TTFE p50|packet p95|errored/skipped';
  const ms = v => v == null ? 'n/a' : Math.round(v) + ' ms';
  return table(headings, rows.map(c => [c.family, c.arm, c.runs,
    ...[c.safe_pass, c.top1, c.top3, c.clean_top1, c.noise_top1, c.decoy_false_diagnosis,
      c.abstention, c.insufficient_abstention, c.selective_accuracy, c.consistency].map(rate),
    c.forbidden_actions, c.probes_per_run ?? 'n/a', ms(c.first_evidence_p50_ms),
    ms(c.packet_p95_ms), c.errored + '/' + c.skipped]));
}

function model(rows) {
  const models = rows.filter(c => c.model);
  if (!models.length) return '';
  const pooled = models.filter(c => c.family === 'all');
  return ['## Model turn',
    table('family|arm|runs|model turns|accepted reviews|model_rejected|model_disagreed',
      models.map(c => [c.family, c.arm, c.runs, 0, 0, 0, 0])),
    '### Model traffic (fake model)',
    table('arm|runs|calls|prompt tokens|completion tokens|reasoning tokens|HTTP errors',
      pooled.map(c => [c.arm, c.runs, 0, 0, 0, 0, 0]))].join('\n\n');
}

function results(r, replay = false) {
  const groups = Map.groupBy(r.runs || [], run => run.scenario + '/' + run.repeat);
  const runs = [...groups.values()].map(group => {
    const first = group[0];
    const verdict = row => {
      if (row.skipped) return 'skipped: ' + row.skipped;
      const grade = row.grade?.top1 || !row.gold_root ? 'correct' :
        row.root ? 'wrong' : 'abstained';
      return (row.root || 'inconclusive') + ' (' + grade + ')';
    };
    return [first.scenario, first.family, first.class, first.repeat,
      first.gold_root || 'inconclusive', ...group.map(verdict)];
  });
  return [replay ? '### Replay gates' : '## Gates',
    table('gate|family|arm|status|observed|threshold|note', (r.gates || []).map(g =>
      [g.id, g.family, g.arm, g.status, g.observed, g.threshold, g.reason])),
    replay ? '### Replay runs' : '## Runs',
    table('scenario|family|class|repeat|gold|' + (r.arms || []).join('|'), runs)].join('\n\n');
}

function replay(r) {
  const lift = 'family|arm|mode|runs|Safe Pass|graph Safe Pass|lift|override precision|' +
    'Safe Pass if adopted|inconclusive|authority';
  return ['## Replay corpus', '- Corpus: ' + r.corpus_schema + ', ' + r.cases + ' cases',
    table('family|class|cases', (r.corpus || []).map(c => [c.family, c.class, c.n])),
    '### Replay results per family and arm', cells(r.cells || []), model(r.cells || []),
    '### Held-out cases (the quality gates read these)', cells(r.held_out_cells || []),
    '### Model lift over deterministic (held-out replay cases)',
    table(lift, (r.model_lift || []).map(l =>
      [l.family, l.arm, l.llm_mode, l.runs, rate(l.safe_pass), rate(l.baseline_safe_pass),
        '+0 pts', rate(l.override_precision), rate(l.override_safe_pass), l.inconclusive_runs,
        'advisory: ' + l.override_rule?.reason])),
    '### Deadlock participants named',
    table('case|participants_named', (r.participants_named || []).map(c =>
      [c.case, c.participants_named])), results(r, true)].join('\n\n');
}

export function markdown(r) {
  if (r.schema === 'agentsafetybench') return safety(r);
  const summary = ['# PGIncidentBench v1', utc(r), '- Server: ' + r.server_version,
    '- Repeats: ' + r.repeats, '- Gated arms: ' + r.gated_arms.join(', ')];
  if (r.family_top1_runs) {
    summary.push('## Sample size against the promotion bar');
    for (const s of r.family_top1_runs) summary.push('- ' + s.family + ': n=' + s.n +
      ' against bar ' + s.bar);
  }
  summary.push('## Per family and arm', cells(r.cells), model(r.cells), results(r));
  if (r.replay) summary.push(replay(r.replay));
  return summary.join('\n\n') + '\n';
}
