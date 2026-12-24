import { render, screen } from '@testing-library/react'
import { expect, it } from 'vitest'
import { RecommendationsTab } from './RecommendationsTab'

// The same saved change can appear while the worker is still checking it.
// No asynchronous reads or concurrent writes until technical details open.
it.each([
  ['approved', '', 'Starts soon'],
  ['applying', '', 'Working'],
  ['applied', '', 'Done, checking that it helps'],
  ['verifying', 'pending', 'Done, checking that it helps'],
  ['verifying', null, 'Done, checking that it helps'],
  ['verifying', 'regressed', 'Needs a look'],
  ['verifying', 'unverifiable', 'Done, cannot be measured'],
  ['verifying', 'unexpected', 'Needs a look'],
  ['verified', 'success', 'Done'],
  ['inconclusive', 'missing', 'Needs a look'],
  ['inconclusive', 'unverifiable', 'Done, cannot be measured'],
  ['reverted', 'regressed', 'Undone'],
  ['failed', '', 'Did not run'],
  ['abandoned', '', 'Did not run'],
  [null, '', 'Needs a look'],
  ['invalid', '', 'Needs a look'],
])('describes %s with verdict %s using the change vocabulary', (state, verdict, expected) => {
  const row = { id: 123, state, verdict, action_type: 'create_index' }
  render(<RecommendationsTab database="orders" items={[row]} />)
  expect(screen.getByText(expected)).toBeVisible()
  expect(screen.getByTestId('proposed-change')).not.toHaveTextContent(
    /Verifying result|Done, it helped|Outcome inconclusive|Verification completed/,
  )
})
