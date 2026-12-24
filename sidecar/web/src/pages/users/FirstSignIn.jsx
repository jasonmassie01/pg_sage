import { CopyHandoff } from '../../components/CopyHandoff'

const command = 'docker logs pg_sage 2>&1 | grep "INITIAL ADMIN PASSWORD"'

export function FirstSignIn({ helpRef }) {
  return (
    <details ref={helpRef} className="mt-4 text-sm">
      <summary className="cursor-pointer">First time here?</summary>
      <p className="my-2">Sign in as <code>admin@pg-sage.local</code>. The first password
        is in the pg_sage log, on the line marked INITIAL ADMIN PASSWORD.</p>
      <code className="block whitespace-pre-wrap">{command}</code>
      <CopyHandoff text={command} label="Copy command" />
      <p>Without Docker, look where you started pg_sage. Keep the password private.</p>
    </details>
  )
}
