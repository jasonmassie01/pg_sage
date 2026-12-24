import { act, screen, waitFor } from '@testing-library/react'
import { expect, vi } from 'vitest'

// A redirect can mount a second page after the first module settles.
// For the fake-clock startup check, avoid advancing the Inbox poll.
export async function settleView() {
  const loaded = () => expect(screen.queryByTestId('view-loading')).toBeNull()
  if (vi.isFakeTimers()) {
    await act(async () => { await vi.dynamicImportSettled() })
    loaded()
  } else {
    await waitFor(loaded)
  }
  expect(screen.queryByTestId('view-unavailable')).toBeNull()
}
