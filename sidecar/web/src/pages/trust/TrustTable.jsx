import { blocker, classTitle, limitation, reportedMode } from '../autonomy/firstDay'
import { checkText } from '../autonomy/checkText'
import { holdsText } from '../autonomy/holdsText'
import { ShadowDecisions, ShadowSummary } from './ShadowDecisions'
import { formatTime } from '../../lib/time'
import { modeSentence } from '../../lib/autonomy'

// One database's trust grid for one kind (self-initiated classes or
// incident remediations): level, evidence counts, last change and why,
// and the path to the next level (roadmap 1.2).

const muted = { color: 'var(--text-secondary)' }
const strong = { color: 'var(--text-primary)' }

const KIND_TITLE = {
  self_initiated: 'Self-initiated actions',
  incident: 'Incident remediations',
}

const KIND_NOTE = {
  self_initiated: 'Tuning classes earn trust only from improved outcomes; hygiene '
    + 'classes also from neutral outcomes that held. A regressed outcome, an operator '
    + 'rollback or a rejection demotes the class one level.',
  incident: 'Earned from bench, shadow-review and live-recovery evidence '
    + '(see History, downgrades, bench and game days below).',
}

export function TrustTable({ database, kind, rows, isAdmin, onRevalidate, shadow = [], compact }) {
  if (rows.length === 0) return null
  const hasMode = rows.some(r => typeof r.mode === 'string' && r.mode !== '')
  return (
    <div data-testid={`trust-section-${database}-${kind}`} className="space-y-1">
      <h4 className="text-xs font-semibold uppercase tracking-wide" style={muted}>
        {KIND_TITLE[kind] || kind}
      </h4>
      {rows.map(row => (
        <TrustRow key={`${row.family}-${row.class}`} database={database} compact={compact}
          row={row} isAdmin={isAdmin} onRevalidate={onRevalidate} hasMode={hasMode}
          shadow={shadow.find(s => s.family === row.family && s.class === row.class)} />
      ))}
      <p className="text-xs" style={muted}>{KIND_NOTE[kind]}</p>
    </div>
  )
}

function TrustRow({ database, row, isAdmin, onRevalidate, shadow, hasMode, compact }) {
  const limited = limitation(row)
  return (
    <details data-testid={`trust-row-${database}-${row.family}-${row.class}`}
      className="autonomy-class" open={!compact}>
      <summary>
        <strong>{classTitle(row)}</strong>{' '}
        <span>· {String(row.family || 'Unknown family').replaceAll('_', ' ')}</span>
        {hasMode && <span className="block">{sentence(row)}</span>}
        {limited && <span style={{ color: 'var(--yellow)' }}>{limited}</span>}
        {blocker(row) && <span className="block">{blocker(row)}</span>}
        {row.pending && <span className="block">Waiting promotion</span>}
      </summary>
      <dl className="autonomy-info">
        <div>
          <dt>Class</dt>
          <dd>{row.family} / {row.class} · {row.reversibility}
            {row.outcome_class && row.outcome_class !== row.class &&
              <div>verified as {row.outcome_class}</div>}
          </dd>
          {hasMode && <><dt className="mt-2">What pg_sage may do</dt>
            <dd><ModeCell row={row} /></dd></>}
        </div>
        <div><dt>Earned level</dt><dd>
          <Level row={row} />
          <MajorCap database={database} row={row} isAdmin={isAdmin} onRevalidate={onRevalidate} />
        </dd></div>
        <div><dt>Evidence</dt><dd data-testid="trust-evidence">
          <Evidence counts={row.evidence || {}} />
          {row.bench && <BenchReport bench={row.bench} />}
          {shadow && <div className="mt-1">
            <ShadowSummary summary={shadow} />
            <ShadowDecisions database={database} cls={row.class} />
          </div>}
        </dd></div>
        <div><dt>Last change</dt><dd data-testid="trust-last-change">
          <LastChange change={row.last_change || {}} />
        </dd></div>
        <div><dt>Path to next level</dt><dd data-testid="trust-next">
          <NextLevel row={row} />
        </dd></div>
      </dl>
    </details>
  )
}

function sentence(row) {
  return reportedMode(row) === 'unknown' ? 'Mode unknown' : modeSentence(row.mode)
}

function Level({ row }) {
  return (
    <div className="space-y-0.5">
      <div style={strong}>
        <span data-testid="trust-level">{row.level}</span>
        <span style={muted}> of cap </span>
        <span data-testid="trust-cap">{row.cap}</span>
      </div>
      {row.effective && (
        <div style={muted}>
          now <span data-testid="trust-effective">{row.effective}</span>
        </div>
      )}
      {row.holds_until && (
        <div data-testid="trust-holds-until" style={muted}>
          {holdsText(row.level, row.holds_until, row.expiring_checks)}
        </div>
      )}
      {row.provenance && row.provenance !== 'ledger' && (
        <span data-testid="trust-provenance" title={row.provenance_ref || ''}
          className="inline-block rounded px-1.5"
          style={{ border: '1px solid var(--border)' }}>
          {row.provenance.replace('_', ' ')}
        </span>
      )}
      {(row.downgrades || []).map(d => (
        <div key={d.reason} style={{ color: 'var(--red)' }}>
          capped: {d.reason}{d.detail ? ` (${d.detail})` : ''}
        </div>
      ))}
    </div>
  )
}

function Evidence({ counts }) {
  const parts = [
    `${counts.improved || 0} improved`,
    `${counts.neutral || 0} neutral`,
    `${counts.regressed || 0} regressed`,
    `${counts.rolled_back || 0} rolled back`,
    `${counts.rejected || 0} rejected`,
  ]
  const unknown = (counts.insufficient || 0) + (counts.unverifiable || 0)
  const shadowScored = (counts.shadow_correct || 0) + (counts.shadow_incorrect || 0)
    + (counts.shadow_neutral || 0)
  return (
    <span>
      {parts.join(' · ')}
      {unknown > 0 && <span> ({unknown} not judged)</span>}
      {shadowScored > 0 && (
        <div>
          shadow evidence: {counts.shadow_correct || 0} shadow correct
          {' · '}{counts.shadow_incorrect || 0} shadow incorrect
          {' · '}{counts.shadow_neutral || 0} shadow neutral
        </div>
      )}
    </span>
  )
}

// BenchReport is the report the row's bench checks read: the newest that
// counts for this build, whatever its origin (earned-10).
function BenchReport({ bench }) {
  const generated = bench.generated_at
    ? `, generated ${formatTime(bench.generated_at)}` : ''
  return (
    <div data-testid="trust-bench" data-origin={bench.origin || ''}
      title={`bench report ${bench.id || ''}${generated}`}>
      bench: {bench.provenance}
    </div>
  )
}

function LastChange({ change }) {
  if (!change.at) return <span>default (never changed)</span>
  return (
    <span>
      <span style={strong}>{change.event || 'changed'}</span>
      {' '}{formatTime(change.at)}
      {change.by && <span> by {change.by}</span>}
      {change.reason && <div>{change.reason}</div>}
    </span>
  )
}

// earned-07: a self-initiated L3 granted on another PostgreSQL major runs at
// L2 until improved outcomes on the new major, or an admin, re-validate it.
function MajorCap({ database, row, isAdmin, onRevalidate }) {
  if (!row.major_cap) return null
  return (
    <div data-testid="trust-major-cap" style={{ color: 'var(--red)' }}>
      {row.major_cap.text}
      {!isAdmin && <p style={muted}>Only an admin can re-approve this level.</p>}
      {isAdmin && onRevalidate && (
        <button type="button" className="ml-2 rounded px-2 py-0.5"
          style={{ border: '1px solid var(--green)', color: 'var(--green)' }}
          onClick={() => onRevalidate(database, row.family, row.class)}>
          Re-approve
        </button>
      )}
    </div>
  )
}

// ModeCell is the class's sentence on the one autonomy scale (ux-06b) and
// why, the limiting input first; the server computes both from the gate's
// own inputs.
function ModeCell({ row }) {
  const because = Array.isArray(row.mode_because) ? row.mode_because : []
  return (
    <div data-testid="trust-mode" data-mode={row.mode || ''}>
      <div className="font-semibold" style={strong}>{sentence(row)}</div>
      {because.length > 0 && (
        <ul className="list-disc pl-4" data-testid="trust-mode-because" style={muted}>
          {because.map(why => <li key={why}>{why}</li>)}
        </ul>
      )}
    </div>
  )
}

function NextLevel({ row }) {
  if (row.pending) {
    return (
      <div>
        Promotion to {row.pending.to} is listed under Waiting
        promotions.
        {row.bench && (
          <div data-testid="trust-pending-bench">
            Deciding bench report: {row.bench.provenance}
          </div>
        )}
      </div>
    )
  }
  if (!row.next) {
    if (row.reversibility === 'irreversible') {
      return <span>Irreversible: never above L1 on pg_sage&apos;s own initiative.</span>
    }
    return <span>At its cap ({row.cap}).</span>
  }
  if (row.next.met) {
    return <span>Evidence met for {row.next.target}. An operator or admin can use
      Evaluate now under History. An admin decides whether to grant it.</span>
  }
  const unmet = (row.next.checks || []).filter(c => !c.met)
  return (
    <ul className="list-disc pl-4">
      {unmet.map(c => (
        <li key={c.name}>
          {checkText(c)}
          {c.eta && <span style={strong}> (ETA {formatTime(c.eta)})</span>}
        </li>
      ))}
    </ul>
  )
}
