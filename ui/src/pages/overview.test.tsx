import { render, screen } from '@testing-library/react'
import { MemoryRouter } from 'react-router'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { json, stubFetch } from '@/test/fetch'
import type { Overview as OverviewData, OverviewTotals } from '@/lib/types'
import Overview from './overview'

vi.mock('@/lib/session', () => ({ session: { csrf: 'tok', name: 'root', provider: 'oidc', roles: ['insights'], components: ['insights'] } }))
vi.mock('@/components/daily-chart', () => ({ DailyChart: () => null }))
afterEach(() => vi.unstubAllGlobals())

const totals = (incomplete: number): OverviewTotals => ({
  reviews: 12, findings: 40, errors: 6, repos: 3, files: 30, incomplete, empty: false, by_severity: { critical: 1, error: 5, warning: 14, info: 12, nit: 8 }, by_class: [],
})
const overview = (incomplete: number): OverviewData => ({ overview: totals(incomplete), prior: totals(0), series: [], severities: ['nit', 'info', 'warning', 'error', 'critical'] })

// The page asks for the default period when the address names none.
function open(incomplete: number, path = '/insights', query = '?days=30') {
  stubFetch({
    [`GET /v1/insights/overview${query}`]: () => json(overview(incomplete)),
    [`GET /v1/insights/hotspots${query}&page_size=5`]: () => json({ items: [], next_cursor: '' }),
    [`GET /v1/reviews${query}&page_size=5`]: () => json({ items: [], next_cursor: '' }),
  })
  return render(
    <MemoryRouter initialEntries={[path]}>
      <Overview />
    </MemoryRouter>,
  )
}

describe('the overview banner for reviews that did not finish', () => {
  it('links to the unfinished reviews with an icon whose name says where it goes and how many', async () => {
    open(16, '/insights?days=7&repo=acme%2Fapi', '?days=7&repo=acme%2Fapi')
    const link = await screen.findByRole('link', { name: 'Show the 16 reviews that did not finish' })
    const target = new URL(link.getAttribute('href')!, 'http://hub')
    expect(target.pathname).toBe('/insights/reviews')
    expect(target.searchParams.get('complete')).toBe('false')
    expect(target.searchParams.get('days')).toBe('7')
    expect(target.searchParams.get('repo')).toBe('acme/api')
    expect(link).toHaveTextContent('') // an icon, with no words to trace back to the title
    expect(screen.queryByText('See them')).not.toBeInTheDocument()
  })

  it('names the one review when exactly one did not finish', async () => {
    open(1)
    expect(await screen.findByRole('link', { name: 'Show the review that did not finish' })).toHaveAttribute('href', '/insights/reviews?complete=false')
    expect(screen.getByText('1 review did not finish')).toBeInTheDocument()
  })

  it('shows no banner when every review finished', async () => {
    open(0)
    await screen.findByText('Reviews')
    expect(screen.queryByText(/did not finish/)).not.toBeInTheDocument()
    expect(screen.queryByRole('link', { name: /did not finish/ })).not.toBeInTheDocument()
  })
})
