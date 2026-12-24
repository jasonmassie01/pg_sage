import { citationKey, citationNumbers, statementRefs, statusLabel } from '../../lib/ask'
import { CitationList, CitationMarkers } from './Citations'
import { AnswerActions } from './AnswerActions'

// Answer renders one Ask Sage answer from its structured fields (never the
// server's pre-rendered text, never as HTML): the question, a status badge,
// cited statements, what could not be verified, claims the citation filter
// dropped, the evidence list and any actions set in motion.

const muted = { color: 'var(--text-secondary)' }
const strong = { color: 'var(--text-primary)' }
const list = v => (Array.isArray(v) ? v : [])

const STATUS_COLORS = {
  answered: 'var(--green, #38a169)',
  not_observed: 'var(--text-secondary)',
}

export function Answer({ answer, onRetry }) {
  const citations = list(answer.citations)
  const numbers = citationNumbers(citations)
  const byKey = new Map(citations.map(c => [citationKey(c), c]))
  return (
    <article data-testid={`ask-answer-${answer.id}`} className="rounded p-4 space-y-3"
      style={{ background: 'var(--bg-card)', border: '1px solid var(--border)' }}>
      <div className="flex items-start gap-3">
        <p data-testid="ask-question" className="flex-1 font-medium" style={strong}>
          {answer.question}
        </p>
        {answer.read_only && (
          <span data-testid="ask-read-only" className="rounded px-2 py-0.5 text-xs"
            title="Asked read-only: nothing could be queued, opened or proposed"
            style={{ ...muted, border: '1px solid var(--border)' }}>
            Answer only
          </span>
        )}
        <StatusBadge status={answer.status} />
      </div>
      {list(answer.statements).map((s, i) => (
        <p key={i} data-testid="ask-statement" className="text-sm" style={strong}>
          {s.text}
          <CitationMarkers ids={statementRefs(s)} numbers={numbers} byId={byKey}
            database={answer.database} />
        </p>
      ))}
      <StatusMessage answer={answer} onRetry={onRetry} />
      <NotVerified items={list(answer.not_verified)} />
      <Dropped items={list(answer.dropped)} />
      <AnswerActions actions={list(answer.actions)} />
      <CitationList citations={citations} database={answer.database} />
    </article>
  )
}

function StatusBadge({ status }) {
  const color = STATUS_COLORS[status] || 'var(--yellow, #d69e2e)'
  return (
    <span data-testid="ask-status" className="rounded px-2 py-0.5 text-xs"
      style={{ color, border: `1px solid ${color}` }}>
      {statusLabel(status)}
    </span>
  )
}

const stopReasons = new Map([
  ['max_tokens', 'The reply reached the length limit.'],
  ['token_budget', 'The reply reached the length limit.'],
  ['timeout', 'The model took too long to reply.'],
  ['wall_clock', 'The time limit ran out.'],
  ['max_steps', 'The model reached the step limit.'],
  ['rate_limited', 'The model is busy. Try again later.'],
  ['cancelled', 'The request was cancelled.'],
])

function StatusMessage({ answer, onRetry }) {
  const reason = !answer.problem?.text && answer.status === 'incomplete'
    ? stopReasons.get(answer.stop) : null
  const fallback = {
    budget_exhausted: "Today's AI budget is used up. Built-in questions still work.",
    llm_unavailable: 'Connect a model in Settings or choose a built-in question.',
    incomplete: 'The answer was cut short. Check the evidence below.',
  }
  const text = answer.problem?.text || fallback[answer.status]
  if (!text) return null
  const safeRetry = onRetry && answer.problem?.retry && !list(answer.actions).length
  return <div role="status" data-testid="ask-status-message" className="space-y-2 text-sm">
    {list(answer.statements).length > 0 && <p>This is only part of the answer.</p>}
    <p style={muted}>{text}</p>
    {reason && <>
      <p>{reason}</p>
      <details><summary>Details</summary><code>{answer.stop}</code></details>
    </>}
    {safeRetry && <button type="button" className="btn btn-secondary"
      onClick={() => onRetry(answer.question)}>Try again</button>}
  </div>
}

function NotVerified({ items }) {
  if (!items.length) return null
  return (
    <div data-testid="ask-not-verified">
      <h3 className="text-xs font-semibold uppercase" style={muted}>Could not verify</h3>
      <ul className="list-disc ml-5 text-sm" style={muted}>
        {items.map((t, i) => <li key={i}>{t}</li>)}
      </ul>
    </div>
  )
}

function Dropped({ items }) {
  if (!items.length) return null
  return (
    <details data-testid="ask-dropped" className="text-sm">
      <summary className="cursor-pointer text-xs" style={muted}>
        {items.length} dropped
      </summary>
      <ul className="ml-5 mt-1 space-y-1">
        {items.map((d, i) => (
          <li key={i} data-testid="ask-dropped-item" style={muted}>
            <span className="rounded px-1 mr-2 text-xs"
              style={{ color: 'var(--red)', border: '1px solid var(--red)' }}>
              not verified
            </span>
            <s>{d.text}</s> <span className="text-xs">({d.reason})</span>
          </li>
        ))}
      </ul>
    </details>
  )
}
