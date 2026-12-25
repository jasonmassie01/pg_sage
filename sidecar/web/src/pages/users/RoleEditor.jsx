import { useState } from 'react'

const roles = ['viewer', 'operator', 'admin']

export function RoleEditor({ user, locked, lockTitle, askConfirm, onSave }) {
  const [choice, setChoice] = useState(user.role)
  const [busy, setBusy] = useState(false)
  const changed = choice !== user.role
  async function save() {
    if (busy || locked || !changed) return
    setBusy(true)
    try {
      if (roles.indexOf(choice) > roles.indexOf(user.role) && !await askConfirm({
        title: `Make ${user.email} an ${choice}?`,
        action: `Make ${choice}`,
        consequence: choice === 'admin'
          ? 'An admin can change every setting, add people and let pg_sage act alone.'
          : 'An operator can approve changes on databases they manage.',
      })) return
      await onSave(user, choice)
    } finally {
      setBusy(false)
    }
  }
  return (
    <div className="flex flex-wrap gap-2 items-center">
      <select value={choice} aria-label={`Role for ${user.email}`}
        className="rounded p-2 text-sm" style={{ background: 'var(--bg-main)' }}
        onChange={e => setChoice(e.target.value)} disabled={locked || busy}
        title={lockTitle} data-testid="user-role-select">
        {roles.map(role => <option key={role} value={role}>{role}</option>)}
      </select>
      {!locked && <button type="button" className="underline disabled:no-underline"
        aria-label={`Save role for ${user.email}`}
        disabled={!changed || busy} onClick={save}>
        {busy ? 'Saving…' : 'Save'}
      </button>}
      {locked && <small>{lockTitle}</small>}
    </div>
  )
}
