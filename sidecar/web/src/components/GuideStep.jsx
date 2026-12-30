// Only describe verified work. The same guidance appears in desktop About
// and phone Help. Neither entry point grants access or sends a decision.
const steps = {
  setup: 'Confirm the address and the database name. Test the connection before saving. '
    + 'You can skip AI and finish the checks without it.',
  upgrade: 'Choose a target Postgres version. Check each blocker and any missing evidence '
    + 'before arranging the upgrade with the owner.',
  'upgrade-history': 'Choose a revision to inspect. Verify the server before using these steps.',
  migration: 'Pick the database and paste the SQL you plan to run. Check lock risks '
    + 'and review any suggested changes. The check does not run the migration.',
  inventory: 'Select the database that needs attention. Check when it last reported '
    + 'before relying on its issue count.',
  inbox: 'Check the database, evidence and last attempt on the first item. '
    + 'If no decision is waiting, check for a recovery warning before leaving.',
  actions: 'Check the database, SQL, rollback and stop conditions. Approval does not mean '
    + 'the change ran. Verify execution and the measured result in the outcome ledger.',
  cases: 'Check what the previous operator tried. Compare the latest evidence '
    + 'with that change before opening another request.',
  review: 'Start with the highest impact issue. Read its evidence and gaps. '
    + 'A proposed fix still needs review in Changes.',
  ask: 'Name the symptom and time range. Check when the cited evidence was collected '
    + 'before relying on the answer.',
  ledger: 'Match the database and change. Compare the expected and measured results. '
    + 'A pending measurement leaves the benefit unknown.',
  notifications: 'Find the latest delivery attempt for this database. '
    + 'Check for a failure or retry before escalating a missing alert.',
  agents: 'Match the agent to its owner and database. Check its access, recent work '
    + 'and limits before asking an administrator to expand access.',
  queries: 'Pick a busy statement. Compare time per call and call count in the same '
    + 'window to separate a slowdown from heavier traffic.',
  query: 'Check the database and statement ID. Compare calls and time per call across '
    + 'the same periods before attributing a slowdown to a new plan.',
  slos: 'Start with the target consuming its allowance fastest. '
    + 'Check for gaps in the measurement before treating a quiet period as healthy.',
  facts: 'Match the claim to the database and the evidence from its owner. '
    + 'Check whether it has been confirmed.',
  breakroom: 'Pause the rotation to read a card. Open Template credits for the sources.',
  runbooks: 'Match the version to the incident. Check the signature and review '
    + 'the evidence behind each proposed change.',
  database: 'Check the collection time and connection first. If either is missing, '
    + 'ask the administrator to check monitoring before trusting the snapshot.',
  profile: 'Confirm the account and role before requesting more access from an administrator.',
}

const adminSteps = {
  databases: 'Check the connection and last collection. Confirm who owns a new database '
    + 'and what pg_sage may do before enabling changes.',
  settings: 'Confirm which database or instance will change. Review the saved value '
    + 'and the proposed value together before saving.',
  users: 'Confirm the account and grant only the role needed. Review its PostgreSQL '
    + 'permissions separately.',
}

const viewerSteps = {
  actions: 'Send the database, request and evidence to an operator. Approval alone does '
    + 'not mean the change ran. Check the outcome ledger.',
  inbox: 'Check the database and last attempt. Share the evidence and any recovery '
    + 'warning with an operator.',
  review: 'Open the highest impact issue and send its evidence and any gaps to an operator.',
}

function guidance(id, role) {
  if (id === 'autonomy') {
    const review = 'Choose a database and action type. Check what still needs approval. '
    return review + (role === 'admin' ? 'Review the evidence before deciding on a promotion.'
      : 'Share the evidence with an administrator who can decide on the promotion.')
  }
  if (id === 'login') return steps.profile
  if (role === 'viewer' && Object.hasOwn(viewerSteps, id)) return viewerSteps[id]
  if (Object.hasOwn(adminSteps, id)) {
    return role === 'admin' || (!role && id === 'databases') ? adminSteps[id] : null
  }
  return Object.hasOwn(steps, id) ? steps[id] : null
}

export function GuideStep({ id, title, role }) {
  if (['Access denied', 'Page not found', 'Not found'].includes(title)) return null
  const instruction = guidance(id, role)
  if (!instruction) return null
  return <div className="pt-2">
    <strong className="text-xs" style={{ color: 'var(--accent)' }}>Next step</strong>
    <p data-testid="page-next" className="text-sm">{instruction}</p>
  </div>
}
