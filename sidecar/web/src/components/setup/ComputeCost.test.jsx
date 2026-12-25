import { fireEvent, render, screen } from '@testing-library/react'
import { expect, it } from 'vitest'
import { DatabaseForm } from '../../pages/databases/DatabaseForm'
import { ComputeCost } from './ComputeCost'

it('warns before connection and clears the warning when a host is changed', () => {
  render(<DatabaseForm initial={{ host: 'ep-secret.neon.tech.' }} />)
  const warning = screen.getByTestId('compute-cost')
  expect(warning).toHaveTextContent(/Neon/)
  expect(warning).toHaveTextContent(/cost/)
  expect(warning).not.toHaveTextContent(/ep-secret/)
  fireEvent.change(screen.getByTestId('db-host'), { target: { value: 'a.neon.tech.example' } })
  expect(screen.queryByTestId('compute-cost')).toBeNull()
})

it.each([['NEON', 'Neon'], ['LB', 'Lakebase'], ['lakebase', 'Lakebase']])(
  'explains the cost of continuous monitoring for %s',
  (provider, label) => {
    render(<ComputeCost provider={provider} />)
    expect(screen.getByTestId('compute-cost')).toHaveTextContent(label)
    expect(screen.getByTestId('compute-cost')).toHaveTextContent(/awake/)
  },
)

it.each([null, '', 'SM', 'SUPA'])('stays quiet for %s', provider => {
  render(<ComputeCost provider={provider} />)
  expect(screen.queryByTestId('compute-cost')).toBeNull()
})
