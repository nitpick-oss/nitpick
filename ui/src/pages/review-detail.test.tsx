import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter, Route, Routes, useLocation } from 'react-router'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { json, stubFetch } from '@/test/fetch'
import type { Paged } from '@/lib/api'
import type { Review, WithheldFinding } from '@/lib/types'
import ReviewDetail from './review-detail'

vi.mock('@/lib/session', () => ({ session: { csrf: 'tok', name: 'root', provider: 'oidc', roles: ['insights'], components: ['insights'] } }))
afterEach(() => vi.unstubAllGlobals())

const posted = { path: 'pkg/a.go', line: 7, severity: 'error', class: 'bug', title: 'nil deref', rationale: 'x may be nil' }
const dropped = (over: Partial<WithheldFinding> = {}): WithheldFinding => ({
  path: 'internal/indent/indent.go', line: 80, severity: 'critical', class: 'correctness', title: 'shared[:n+1] panics', rationale: 'the slice runs past the end', by: 'Correctness reviewer', reason: 'n is bounded by len(shared) above', ...over,
})
const review = (over: Partial<Review> = {}): Review => ({ id: 'r1', repo: 'acme/api', ref: 'pull/337', at: '2026-12-01T10:56:00Z', result: 'clean', complete: true, findings: [posted], ...over })
const page = (items: WithheldFinding[], over: Partial<Paged<WithheldFinding>> = {}): Paged<WithheldFinding> => ({ items, total: items.length, page: 1, page_size: 20, pages: 1, ...over })

function Where() {
  return <output aria-label="address">{useLocation().search}</output>
}
function open(routes: Parameters<typeof stubFetch>[0], at = '/insights/reviews/r1') {
  const net = stubFetch(routes)
  render(
    <MemoryRouter initialEntries={[at]}>
      <Routes>
        <Route path="/insights/reviews/:id" element={<ReviewDetail />} />
      </Routes>
      <Where />
    </MemoryRouter>,
  )
  return net
}
const withheldUrl = (q = 'page=1&page_size=20') => `GET /v1/reviews/r1/withheld?${q}`

describe('the review page, for findings that were not posted', () => {
  it('says in plain words how many were dropped, and lists each with the check and why', async () => {
    open({
      'GET /v1/reviews/r1': () => json(review({ withheld: 2, withheld_listed: 2 })),
      [withheldUrl()]: () => json(page([dropped(), dropped({ path: 'b.go', line: 3, severity: 'error', title: 'race', by: 'Security reviewer', revised: 'info', reason: 'a hardening note' })])),
    })
    await screen.findByText(/2 findings the reviewer raised, then dropped after a check/)
    expect(screen.getByText(/They are listed below/)).toBeInTheDocument()
    expect(screen.queryByText(/drafted|later stage|held back/)).not.toBeInTheDocument()

    const section = await screen.findByRole('region', { name: 'Not posted' })
    expect(await within(section).findByText('shared[:n+1] panics')).toBeInTheDocument()
    expect(within(section).getByText('Correctness reviewer dropped it: n is bounded by len(shared) above')).toBeInTheDocument()
    expect(within(section).getByText(/Security reviewer agreed this is a real problem but re-rated it from error to info/)).toBeInTheDocument()
  })

  it('has a pager above the table and one below it, and each turns the page', async () => {
    const net = open({
      'GET /v1/reviews/r1': () => json(review({ withheld: 45, withheld_listed: 45 })),
      [withheldUrl()]: () => json(page([dropped({ title: 'first page' })], { total: 45, pages: 3 })),
      [withheldUrl('page=2&page_size=20')]: () => json(page([dropped({ title: 'second page' })], { total: 45, pages: 3, page: 2 })),
      [withheldUrl('page=3&page_size=20')]: () => json(page([dropped({ title: 'third page' })], { total: 45, pages: 3, page: 3 })),
    })
    const user = userEvent.setup()
    await screen.findByText('first page')
    const top = screen.getByRole('navigation', { name: 'Pages, above the table' })
    const bottom = screen.getByRole('navigation', { name: 'Pages, below the table' })
    expect(screen.getAllByText('Showing 1 to 20 of 45')).toHaveLength(2)

    await user.click(within(top).getByRole('button', { name: 'Next page' }))
    expect(await screen.findByText('second page')).toBeInTheDocument()
    expect(screen.queryByText('first page')).not.toBeInTheDocument()
    expect(screen.getByLabelText('address')).toHaveTextContent('page=2')
    await user.click(within(bottom).getByRole('button', { name: 'Next page' }))
    expect(await screen.findByText('third page')).toBeInTheDocument()
    expect(net.calls.map((c) => c.url)).toEqual(['/v1/reviews/r1', '/v1/reviews/r1/withheld?page=1&page_size=20', '/v1/reviews/r1/withheld?page=2&page_size=20', '/v1/reviews/r1/withheld?page=3&page_size=20'])
  })

  it('opens on the page the address names, and asks for the size chosen from the first page', async () => {
    const net = open(
      {
        'GET /v1/reviews/r1': () => json(review({ withheld: 45, withheld_listed: 45 })),
        [withheldUrl('page=3&page_size=20')]: () => json(page([dropped({ title: 'the third page' })], { total: 45, pages: 3, page: 3 })),
        [withheldUrl('page=1&page_size=50')]: () => json(page([dropped({ title: 'fifty at a time' })], { total: 45, pages: 1, page_size: 50 })),
      },
      '/insights/reviews/r1?page=3',
    )
    const user = userEvent.setup()
    await screen.findByText('the third page')
    await user.click(screen.getAllByRole('combobox')[0])
    await user.click(await screen.findByRole('option', { name: '50' }))
    expect(await screen.findByText('fifty at a time')).toBeInTheDocument()
    expect(net.calls.at(-1)?.url).toBe('/v1/reviews/r1/withheld?page=1&page_size=50')
  })

  // Rule 10: a count with no details is a review kept before they were. The page must say so,
  // and must not ask for a list that is not there or draw an empty table.
  it('says the details were not kept for an older review, and asks for nothing', async () => {
    const net = open({ 'GET /v1/reviews/r1': () => json(review({ withheld: 3 })) })
    await screen.findByText(/3 findings the reviewer raised, then dropped after a check/)
    expect(screen.getByText(/The details were not kept for this review/)).toBeInTheDocument()
    expect(screen.queryByText(/listed below/)).not.toBeInTheDocument()
    expect(screen.queryByRole('region', { name: 'Not posted' })).not.toBeInTheDocument()
    expect(net.calls.map((c) => c.url)).toEqual(['/v1/reviews/r1'])
  })

  it('says how many are listed when fewer than were dropped have their details', async () => {
    open({
      'GET /v1/reviews/r1': () => json(review({ withheld: 340, withheld_listed: 6 })),
      [withheldUrl()]: () => json(page(Array.from({ length: 6 }, (_, i) => dropped({ title: `d${i}` })))),
    })
    expect(await screen.findByText(/340 findings the reviewer raised/)).toBeInTheDocument()
    expect(screen.getByText(/6 of them are listed below/)).toBeInTheDocument()
    expect(await screen.findByText('d5')).toBeInTheDocument()
  })

  it('shows nothing about it, and asks for nothing, when nothing was dropped', async () => {
    const net = open({ 'GET /v1/reviews/r1': () => json(review()) })
    await screen.findByText('nil deref')
    expect(screen.queryByText('Not posted')).not.toBeInTheDocument()
    expect(screen.queryByRole('region', { name: 'Not posted' })).not.toBeInTheDocument()
    expect(net.calls).toHaveLength(1)
  })

  // A shared link to page 9 of a review with one page. The summary above says all six are
  // listed, so an empty-state that said they were not kept would contradict the page it is on.
  it('says a page past the last has nothing, and does not claim the details were not kept', async () => {
    open(
      {
        'GET /v1/reviews/r1': () => json(review({ withheld: 6, withheld_listed: 6 })),
        [withheldUrl('page=9&page_size=20')]: () => json(page([], { total: 6, pages: 1, page: 9 })),
      },
      '/insights/reviews/r1?page=9',
    )
    const section = await screen.findByRole('region', { name: 'Not posted' })
    expect(await within(section).findByText('Nothing on this page')).toBeInTheDocument()
    expect(screen.getByText(/6 of them are listed below|They are listed below/)).toBeInTheDocument()
    expect(screen.queryByText(/were not kept/)).not.toBeInTheDocument()
  })

  it('keeps the review in view and offers to try again when the findings cannot be read', async () => {
    let tries = 0
    open({
      'GET /v1/reviews/r1': () => json(review({ withheld: 1, withheld_listed: 1 })),
      [withheldUrl()]: () => (tries++ === 0 ? json({ error: 'could not read the findings' }, 500) : json(page([dropped({ title: 'now it loads' })]))),
    })
    const user = userEvent.setup()
    const section = await screen.findByRole('region', { name: 'Not posted' })
    expect(await within(section).findByRole('alert')).toHaveTextContent('could not be loaded')
    expect(screen.getByText('nil deref')).toBeInTheDocument() // the posted findings are still there
    await user.click(within(section).getByRole('button', { name: /try again/i }))
    expect(await within(section).findByText('now it loads')).toBeInTheDocument()
  })
})
