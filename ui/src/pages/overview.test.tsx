import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter, useLocation } from 'react-router'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { json, stubFetch } from '@/test/fetch'
import type { Overview as OverviewData, OverviewTotals } from '@/lib/types'
import Overview from './overview'

vi.mock('@/lib/session', () => ({ session: { csrf: 'tok', name: 'root', provider: 'oidc', roles: ['insights'], components: ['insights'] } }))
vi.mock('@/components/daily-chart', () => ({ DailyChart: () => null }))
afterEach(() => vi.unstubAllGlobals())

const totals = (incomplete: number): OverviewTotals => ({
  reviews: 12, findings: 40, errors: 6, repos: 3, files: 30, incomplete, empty: false, by_severity: { critical: 1, error: 5, warning: 14, info: 12, nit: 8 }, by_class: [],
  usage: { token_reviews: 12, tokens: 480_000, duration_reviews: 12, duration_ms: 12 * 45_000 },
})
const overview = (incomplete: number): OverviewData => ({ overview: totals(incomplete), prior: totals(0), series: [], bucket: 'day', severities: ['nit', 'info', 'warning', 'error', 'critical'] })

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

describe('the chart grouping', () => {
  // One route per request the page makes for this address, so a request it should not make fails by name.
  function openAt(path: string, bucket: string | null, days: number) {
    const base = `?days=${days}`
    const asked = bucket ? `${base}&bucket=${bucket}` : base
    const stub = stubFetch({
      [`GET /v1/insights/overview${asked}`]: () => json({ ...overview(0), bucket: bucket ?? 'day' }),
      [`GET /v1/insights/hotspots${base}&page_size=5`]: () => json({ items: [], next_cursor: '' }),
      [`GET /v1/reviews${base}&page_size=5`]: () => json({ items: [], next_cursor: '' }),
      // After a click the page asks again, and for the same address with the bucket the click chose.
      [`GET /v1/insights/overview${base}&bucket=week`]: () => json({ ...overview(0), bucket: 'week' }),
    })
    const where = { current: '' }
    function Probe() {
      where.current = useLocation().search
      return null
    }
    render(
      <MemoryRouter initialEntries={[path]}>
        <Overview />
        <Probe />
      </MemoryRouter>,
    )
    return { stub, where }
  }
  const overviewUrls = (s: ReturnType<typeof stubFetch>) => s.calls.filter((c) => c.url.startsWith('/v1/insights/overview')).map((c) => c.url)

  it('asks for the daily series without naming a bucket, so the default request is unchanged', async () => {
    const { stub } = openAt('/insights?days=30', null, 30)
    await screen.findByText('Findings per day')
    expect(overviewUrls(stub)).toEqual(['/v1/insights/overview?days=30'])
  })

  it('asks for weeks when Weekly is chosen, and the address and the heading say so', async () => {
    const { stub, where } = openAt('/insights?days=30', null, 30)
    await userEvent.click(await screen.findByRole('button', { name: 'Weekly' }))
    expect(await screen.findByText('Findings per week')).toBeInTheDocument()
    expect(overviewUrls(stub).at(-1)).toBe('/v1/insights/overview?days=30&bucket=week')
    expect(new URLSearchParams(where.current).get('bucket')).toBe('week')
  })

  it('reads the bucket from the address, so a link to the weekly chart opens it', async () => {
    const { stub } = openAt('/insights?days=30&bucket=week', 'week', 30)
    await screen.findByText('Findings per week')
    expect(overviewUrls(stub)).toEqual(['/v1/insights/overview?days=30&bucket=week'])
  })

  it('treats a bucket it does not know as daily and does not send it on', async () => {
    const { stub } = openAt('/insights?days=30&bucket=year', null, 30)
    await screen.findByText('Findings per day')
    expect(overviewUrls(stub)).toEqual(['/v1/insights/overview?days=30'])
  })
})

describe('what the reviews cost', () => {
  const withUsage = (usage: OverviewData['overview']['usage'], reviews = 12): OverviewData => ({ ...overview(0), overview: { ...totals(0), reviews, usage } })
  function openWith(data: OverviewData) {
    stubFetch({
      'GET /v1/insights/overview?days=30': () => json(data),
      'GET /v1/insights/hotspots?days=30&page_size=5': () => json({ items: [], next_cursor: '' }),
      'GET /v1/reviews?days=30&page_size=5': () => json({ items: [], next_cursor: '' }),
    })
    return render(
      <MemoryRouter initialEntries={['/insights?days=30']}>
        <Overview />
      </MemoryRouter>,
    )
  }
  const cost = () => screen.getByRole('region', { name: 'What the reviews cost and took in' })

  it('shows the tokens and the average time when every review reported them', async () => {
    openWith(withUsage({ token_reviews: 12, tokens: 1_500_000, duration_reviews: 12, duration_ms: 12 * 90_000 }))
    await screen.findByText('Tokens used')
    expect(within(cost()).getByText('1.5M')).toBeInTheDocument()
    expect(within(cost()).getByText('1 min 30 s')).toBeInTheDocument()
  })

  it('divides the time by the reviews that reported it and not by every review', async () => {
    openWith(withUsage({ token_reviews: 12, tokens: 1, duration_reviews: 2, duration_ms: 100_000 }))
    await screen.findByText('Average review time')
    expect(within(cost()).getByText('50 s')).toBeInTheDocument()
    expect(within(cost()).getByText('From 2 of 12 reviews. Pipeline time, without queueing')).toBeInTheDocument()
  })

  // Reviews are always counted, so the chart is there even when no review reported tokens or a scope.
  it('draws the reviews per day even when no review reported a usage figure', async () => {
    openWith(withUsage({ token_reviews: 0, tokens: 0, duration_reviews: 0, duration_ms: 0, scope_reviews: 0, files: 0, lines: 0 }))
    await screen.findByText('Reviews per day')
    expect(screen.getByRole('img', { name: /^Reviews per day, \d+ days/ })).toBeInTheDocument()
  })

  it('lists the categories, most frequent first, and calls an empty one uncategorised', async () => {
    const base = overview(0)
    openWith({ ...base, overview: { ...base.overview, by_category: [{ label: 'correctness', n: 9 }, { label: '', n: 4 }] } })
    const card = (await screen.findByText('By category')).closest('[data-slot="card"]') as HTMLElement
    expect(within(card).getByText('correctness')).toBeInTheDocument()
    expect(within(card).getByText('uncategorised')).toBeInTheDocument()
  })

  // A server upgraded after the page sends no by_category: that is no breakdown, not no findings.
  it('says an older server does not report categories and does not call it no findings', async () => {
    const older = overview(0)
    const { by_category: _a, ...without } = older.overview
    openWith({ ...older, overview: without })
    await screen.findByText('By category')
    expect(screen.getByText('This server does not report categories.')).toBeInTheDocument()
  })

  it('says all five are not recorded when no review reported any, and draws no chart', async () => {
    openWith(withUsage({ token_reviews: 0, tokens: 0, duration_reviews: 0, duration_ms: 0, scope_reviews: 0, files: 0, lines: 0, comment_reviews: 0, comments_posted: 0 }))
    await screen.findByText('Average review time')
    expect(within(cost()).getAllByText('Not recorded')).toHaveLength(5)
    expect(screen.getByText('No review in this period reported a scope, so there is nothing to draw.')).toBeInTheDocument()
    expect(screen.getByText('No review in this period reported its tokens, so there is nothing to draw.')).toBeInTheDocument()
    expect(screen.queryByRole('img', { name: /^Tokens per/ })).not.toBeInTheDocument()
  })

  it('shows the lines and files the reviews read, over the reviews that reported a scope', async () => {
    openWith(withUsage({ token_reviews: 12, tokens: 1, duration_reviews: 12, duration_ms: 1, scope_reviews: 5, files: 40, lines: 12_500 }))
    await screen.findByText('Lines reviewed')
    expect(within(cost()).getByText('12.5K')).toBeInTheDocument()
    expect(within(cost()).getByText('40')).toBeInTheDocument()
    expect(within(cost()).getAllByText(/^From 5 of 12 reviews\./)).toHaveLength(2)
  })

  // A reported scope of zero is a run that read nothing, and is not a missing figure.
  it('shows a reported zero for lines, files, and comments and does not call it not recorded', async () => {
    openWith(withUsage({ token_reviews: 12, tokens: 1, duration_reviews: 12, duration_ms: 1, scope_reviews: 12, files: 0, lines: 0, comment_reviews: 12, comments_posted: 0 }))
    await screen.findByText('Lines reviewed')
    expect(within(cost()).getAllByText('0')).toHaveLength(2)
    expect(within(cost()).getByText('0.0')).toBeInTheDocument()
    expect(within(cost()).queryByText('Not recorded')).not.toBeInTheDocument()
  })

  it('shows average comments per PR over only the reviews that reported comment counts', async () => {
    openWith(withUsage({ token_reviews: 12, tokens: 1, duration_reviews: 12, duration_ms: 1, scope_reviews: 12, files: 10, lines: 100, comment_reviews: 4, comments_posted: 10 }))
    await screen.findByText('Average comments per PR')
    expect(within(cost()).getByText('2.5')).toBeInTheDocument()
    expect(within(cost()).getByText(/^From 4 of 12 reviews\./)).toBeInTheDocument()
  })

  // A server upgraded after the page, or a cached page in front of an older server, sends neither the
  // totals nor the per-point fields. That reads as nobody having reported, and does not blank the page.
  it('reads an older server, which sends no usage at all, as no review having reported', async () => {
    const older = overview(0)
    const { usage: _totals, ...totalsWithout } = older.overview
    const { usage: _prior, ...priorWithout } = older.prior
    openWith({ ...older, overview: totalsWithout, prior: priorWithout, series: [{ day: '2026-12-01', through: '2026-12-01', days: 1, reviews: 3, findings: 2, errors: 0, by_severity: { error: 2 } }] })
    await screen.findByText('Average review time')
    expect(within(cost()).getAllByText('Not recorded')).toHaveLength(5)
    expect(screen.getByText('No review in this period reported its tokens, so there is nothing to draw.')).toBeInTheDocument()
    expect(screen.getByText('No review in this period reported a scope, so there is nothing to draw.')).toBeInTheDocument()
  })
})
