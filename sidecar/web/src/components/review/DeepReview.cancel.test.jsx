import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { DeepReview } from './DeepReview'

// Cancelling an investigation is terminal: the run cannot be resumed and its
// observation collection is discarded. It sits next to Pause, so it asks
// first and names the run and database. No concurrent access tests: one
// admin, one run; the in-flight guard is covered in ReviewPage.test.jsx.

let posts
beforeEach(() => {
  posts = []
  vi.stubGlobal('fetch', vi.fn(async (url, init = {}) => {
    posts.push({ url, method: init.method })
    return { ok: true, status: 200, json: async () => ({}), text: async () => '{}' }
  }))
})
afterEach(() => vi.unstubAllGlobals())

const run = { run_id: 6, state: 'waiting_observation', remaining_calls: 1,
  remaining_tokens: 10 }

function view(refresh = vi.fn()) {
  render(<DeepReview database="orders" run={run} admin refresh={refresh} />)
  return refresh
}

describe('Cancel investigation', () => {
  it('asks for confirmation, naming the run, the database and the consequence', () => {
    view()
    fireEvent.click(screen.getByRole('button', { name: 'Cancel investigation' }))
    const dialog = screen.getByRole('dialog', { name: 'Cancel investigation #6 on orders?' })
    expect(dialog).toHaveTextContent('cannot be resumed')
    expect(dialog).toHaveTextContent('Collected observations are discarded')
    expect(posts).toEqual([])
  })

  it('sends nothing when the dialog is dismissed', () => {
    view()
    fireEvent.click(screen.getByRole('button', { name: 'Cancel investigation' }))
    fireEvent.click(screen.getByTestId('confirm-dialog-cancel'))
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(posts).toEqual([])
  })

  it('posts the cancel exactly once after confirmation', async () => {
    const refresh = view()
    fireEvent.click(screen.getByRole('button', { name: 'Cancel investigation' }))
    await act(async () => { fireEvent.click(screen.getByTestId('confirm-dialog-confirm')) })
    await waitFor(() => expect(refresh).toHaveBeenCalledTimes(1))
    expect(posts).toEqual([{ url: '/api/v1/databases/orders/review/runs/6/cancel',
      method: 'POST' }])
    expect(screen.getByRole('status')).toHaveTextContent('Cancellation recorded.')
  })

  it('pauses on one click, without a dialog', async () => {
    view()
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: 'Pause investigation' }))
    })
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(posts.map(p => p.url)).toEqual(['/api/v1/databases/orders/review/runs/6/pause'])
  })

  it('says cancelling leaves existing plans unchanged', () => {
    view()
    expect(screen.getByText(/leaves existing plans unchanged/)).toBeInTheDocument()
    expect(screen.queryByText(/leaves approved plans in place/)).toBeNull()
  })
})
