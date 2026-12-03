import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter, Route, Routes, useLocation } from 'react-router'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { json, stubFetch } from '@/test/fetch'
import type { Paged } from '@/lib/api'
import type { Finding, FindingsPage, Review, WithheldFinding } from '@/lib/types'
import ReviewDetail from './review-detail'

vi.mock('@/lib/session', () => ({ session: { csrf: 'tok', name: 'root', provider: 'oidc', roles: ['insights'], components: ['insights'] } }))
afterEach(() => vi.unstubAllGlobals())

const posted = { path: 'pkg/a.go', line: 7, severity: 'error', class: 'bug', title: 'nil deref', rationale: 'x may be nil' }
const dropped = (over: Partial<WithheldFinding> = {}): WithheldFinding => ({
  path: 'internal/indent/indent.go', line: 80, severity: 'critical', class: 'correctness', title: 'shared[:n+1] panics', rationale: 'the slice runs past the end', by: 'Correctness reviewer', reason: 'n is bounded by len(shared) above', ...over,
})
const review = (over: Partial<Review> = {}): Review => ({ id: 'r1', repo: 'acme/api', ref: 'pull/337', at: '2026-12-01T10:56:00Z', result: 'clean', complete: true, findings_total: 1, ...over })
const raisedPage = (items: Finding[] = [posted], over: Partial<FindingsPage> = {}): FindingsPage => ({ items, total: items.length, all: items.length, classes: ['bug', 'style'], page: 1, page_size: 20, pages: 1, ...over })
const raisedUrl = (q = 'page=1&page_size=20&sort=severity&order=desc') => `GET /v1/reviews/r1/findings?${q}`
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
      [raisedUrl()]: () => json(raisedPage()),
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
      [raisedUrl()]: () => json(raisedPage()),
      [withheldUrl()]: () => json(page([dropped({ title: 'first page' })], { total: 45, pages: 3 })),
      [withheldUrl('page=2&page_size=20')]: () => json(page([dropped({ title: 'second page' })], { total: 45, pages: 3, page: 2 })),
      [withheldUrl('page=3&page_size=20')]: () => json(page([dropped({ title: 'third page' })], { total: 45, pages: 3, page: 3 })),
    })
    const user = userEvent.setup()
    await screen.findByText('first page')
    // The findings above it have pagers too, so these are the ones of the table of what was not posted.
    const section = screen.getByRole('region', { name: 'Not posted' })
    const top = within(section).getByRole('navigation', { name: 'Pages, above the table' })
    const bottom = within(section).getByRole('navigation', { name: 'Pages, below the table' })
    expect(within(section).getAllByText('Showing 1 to 20 of 45')).toHaveLength(2)

    await user.click(within(top).getByRole('button', { name: 'Next page' }))
    expect(await screen.findByText('second page')).toBeInTheDocument()
    expect(screen.queryByText('first page')).not.toBeInTheDocument()
    expect(screen.getByLabelText('address')).toHaveTextContent('np_page=2')
    await user.click(within(bottom).getByRole('button', { name: 'Next page' }))
    expect(await screen.findByText('third page')).toBeInTheDocument()
    expect(net.calls.map((c) => c.url).filter((u) => u.includes('/withheld'))).toEqual(['/v1/reviews/r1/withheld?page=1&page_size=20', '/v1/reviews/r1/withheld?page=2&page_size=20', '/v1/reviews/r1/withheld?page=3&page_size=20'])
  })

  it('opens on the page the address names, and asks for the size chosen from the first page', async () => {
    const net = open(
      {
        'GET /v1/reviews/r1': () => json(review({ withheld: 45, withheld_listed: 45 })),
        [raisedUrl()]: () => json(raisedPage()),
        [withheldUrl('page=3&page_size=20')]: () => json(page([dropped({ title: 'the third page' })], { total: 45, pages: 3, page: 3 })),
        [withheldUrl('page=1&page_size=50')]: () => json(page([dropped({ title: 'fifty at a time' })], { total: 45, pages: 1, page_size: 50 })),
      },
      '/insights/reviews/r1?np_page=3',
    )
    const user = userEvent.setup()
    await screen.findByText('the third page')
    await user.click(within(screen.getByRole('region', { name: 'Not posted' })).getAllByRole('combobox')[0])
    await user.click(await screen.findByRole('option', { name: '50' }))
    expect(await screen.findByText('fifty at a time')).toBeInTheDocument()
    expect(net.calls.at(-1)?.url).toBe('/v1/reviews/r1/withheld?page=1&page_size=50')
  })

  // Rule 10: a count with no details is a review kept before they were. The page must say so,
  // and must not ask for a list that is not there or draw an empty table.
  it('says the details were not kept for an older review, and asks for nothing', async () => {
    const net = open({ 'GET /v1/reviews/r1': () => json(review({ withheld: 3 })), [raisedUrl()]: () => json(raisedPage()) })
    await screen.findByText(/3 findings the reviewer raised, then dropped after a check/)
    expect(screen.getByText(/The details were not kept for this review/)).toBeInTheDocument()
    expect(screen.queryByText(/listed below/)).not.toBeInTheDocument()
    expect(screen.queryByRole('region', { name: 'Not posted' })).not.toBeInTheDocument()
    expect(net.calls.map((c) => c.url).filter((u) => u.includes('/withheld'))).toEqual([])
  })

  it('says how many are listed when fewer than were dropped have their details', async () => {
    open({
      'GET /v1/reviews/r1': () => json(review({ withheld: 340, withheld_listed: 6 })),
      [raisedUrl()]: () => json(raisedPage()),
      [withheldUrl()]: () => json(page(Array.from({ length: 6 }, (_, i) => dropped({ title: `d${i}` })))),
    })
    expect(await screen.findByText(/340 findings the reviewer raised/)).toBeInTheDocument()
    expect(screen.getByText(/6 of them are listed below/)).toBeInTheDocument()
    expect(await screen.findByText('d5')).toBeInTheDocument()
  })

  it('shows nothing about it, and asks for nothing, when nothing was dropped', async () => {
    const net = open({ 'GET /v1/reviews/r1': () => json(review()), [raisedUrl()]: () => json(raisedPage()) })
    await screen.findByText('nil deref')
    expect(screen.queryByText('Not posted')).not.toBeInTheDocument()
    expect(screen.queryByRole('region', { name: 'Not posted' })).not.toBeInTheDocument()
    expect(net.calls.map((c) => c.url)).toEqual(['/v1/reviews/r1', '/v1/reviews/r1/findings?page=1&page_size=20&sort=severity&order=desc'])
  })

  // A shared link to page 9 of a review with one page. The summary above says all six are
  // listed, so an empty-state that said they were not kept would contradict the page it is on.
  it('says a page past the last has nothing, and does not claim the details were not kept', async () => {
    open(
      {
        'GET /v1/reviews/r1': () => json(review({ withheld: 6, withheld_listed: 6 })),
        [raisedUrl()]: () => json(raisedPage()),
        [withheldUrl('page=9&page_size=20')]: () => json(page([], { total: 6, pages: 1, page: 9 })),
      },
      '/insights/reviews/r1?np_page=9',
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
      [raisedUrl()]: () => json(raisedPage()),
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

describe('the review page, for the findings it posted', () => {
  const many = (n: number, from = 0): Finding[] => Array.from({ length: n }, (_, i) => ({ ...posted, title: `finding ${from + i}`, line: from + i }))

  it('asks for one page, and says how many exist and not how many it holds', async () => {
    const net = open({
      'GET /v1/reviews/r1': () => json(review({ findings_total: 45 })),
      [raisedUrl()]: () => json(raisedPage(many(20), { total: 45, all: 45, pages: 3 })),
    })
    await screen.findByText('finding 0')
    expect(screen.getByText('45 findings.')).toBeInTheDocument()
    expect(screen.getAllByText('Showing 1 to 20 of 45').length).toBeGreaterThan(0)
    expect(net.calls.map((c) => c.url)).toEqual(['/v1/reviews/r1', '/v1/reviews/r1/findings?page=1&page_size=20&sort=severity&order=desc'])
  })

  // The address is the state: a copied link has to show the same filter, sort and page.
  it('reads its filter, search, sort and page from the address and sends all of them', async () => {
    const q = 'page=2&page_size=20&sort=path&order=asc&q=nil&severity=error&class=bug&settled=false&path=pkg'
    const net = open(
      {
        'GET /v1/reviews/r1': () => json(review({ findings_total: 45 })),
        [raisedUrl(q)]: () => json(raisedPage(many(3), { total: 23, all: 45, pages: 2, page: 2 })),
      },
      '/insights/reviews/r1?' + q,
    )
    await screen.findByText('finding 0')
    expect(net.calls.at(-1)?.url).toBe(`/v1/reviews/r1/findings?${q}`)
    expect(screen.getByText('23 of 45 findings match these filters.')).toBeInTheDocument()
    expect(screen.getByRole('searchbox', { name: 'Search findings' })).toHaveValue('nil')
  })

  it('writes a filter into the address and asks again from the first page', async () => {
    const net = open(
      {
        'GET /v1/reviews/r1': () => json(review({ findings_total: 45 })),
        [raisedUrl('page=3&page_size=20&sort=severity&order=desc')]: () => json(raisedPage(many(5), { total: 45, all: 45, pages: 3, page: 3 })),
        [raisedUrl('page=1&page_size=20&sort=severity&order=desc&settled=false')]: () => json(raisedPage(many(2), { total: 7, all: 45 })),
      },
      '/insights/reviews/r1?page=3',
    )
    const user = userEvent.setup()
    await screen.findByText('finding 0')
    await user.click(screen.getByRole('combobox', { name: 'Settled' }))
    await user.click(await screen.findByRole('option', { name: 'Not settled' }))
    expect(await screen.findByText('7 of 45 findings match these filters.')).toBeInTheDocument()
    expect(screen.getByLabelText('address')).toHaveTextContent('settled=false')
    expect(screen.getByLabelText('address')).not.toHaveTextContent('page=3')
    expect(net.calls.at(-1)?.url).toBe('/v1/reviews/r1/findings?page=1&page_size=20&sort=severity&order=desc&settled=false')
  })

  it('turns the sort when a column is pressed', async () => {
    const net = open({
      'GET /v1/reviews/r1': () => json(review()),
      [raisedUrl()]: () => json(raisedPage()),
      [raisedUrl('page=1&page_size=20&sort=path&order=asc')]: () => json(raisedPage()),
    })
    const user = userEvent.setup()
    await screen.findByText('nil deref')
    await user.click(screen.getByRole('button', { name: /^File/ }))
    await waitFor(() => expect(net.calls.at(-1)?.url).toBe('/v1/reviews/r1/findings?page=1&page_size=20&sort=path&order=asc'))
  })

  it('says why a finding was not settled, in the row', async () => {
    open({
      'GET /v1/reviews/r1': () => json(review()),
      [raisedUrl()]: () => json(raisedPage([{ ...posted, unresolved: 'the evidence did not fit the expert prompt' }])),
    })
    expect(await screen.findByText('Not settled')).toBeInTheDocument()
    expect(screen.getByText('the evidence did not fit the expert prompt')).toBeInTheDocument()
  })

  // Rule 10: three ways to show no rows, three different messages, and none of them is a blank.
  it('says a finished review with nothing is clean, and asks the server for nothing', async () => {
    const net = open({ 'GET /v1/reviews/r1': () => json(review({ findings_total: 0 })) })
    await screen.findByText('The review finished and reported no findings')
    expect(screen.queryByText(/stopped early|before the review stopped/)).not.toBeInTheDocument()
    expect(net.calls.map((c) => c.url)).toEqual(['/v1/reviews/r1'])
  })

  it('says a review that stopped with nothing is not a clean result', async () => {
    const net = open({ 'GET /v1/reviews/r1': () => json(review({ findings_total: 0, complete: false, result: 'incomplete' })) })
    expect(await screen.findByText('No findings were reported before the review stopped')).toBeInTheDocument()
    expect(screen.getAllByText(/not a clean result/)).toHaveLength(2) // the notice above, and the empty state
    expect(screen.queryByText('The review finished and reported no findings')).not.toBeInTheDocument()
    expect(net.calls).toHaveLength(1)
  })

  it('lists why a review stopped, and says so when the cause was not recorded', async () => {
    open({ 'GET /v1/reviews/r1': () => json(review({ complete: false, result: 'error', incomplete: [{ kind: 'stage', name: 'triage', detail: 'timeout' }, { kind: 'unread', name: 'a.go' }] })), [raisedUrl()]: () => json(raisedPage([])) })
    const list = await screen.findByRole('list', { name: 'Why it stopped' })
    expect(list).toHaveTextContent('The triage stage did not complete (timeout)')
    expect(list).toHaveTextContent('a.go was not reviewed because a batch failed')
  })

  it('does not list causes on a review that finished', async () => {
    open({ 'GET /v1/reviews/r1': () => json(review()), [raisedUrl()]: () => json(raisedPage()) })
    await screen.findByRole('heading', { level: 1 })
    expect(screen.queryByRole('list', { name: 'Why it stopped' })).not.toBeInTheDocument()
  })

  it('says a review kept before causes were stored has no recorded cause', async () => {
    open({ 'GET /v1/reviews/r1': () => json(review({ complete: false, result: 'error' })), [raisedUrl()]: () => json(raisedPage([])) })
    expect(await screen.findByText('This review was kept before the cause was recorded')).toBeInTheDocument()
  })

  it('says a filter that matched nothing is a result, and counts what the review has', async () => {
    open(
      {
        'GET /v1/reviews/r1': () => json(review({ findings_total: 45 })),
        [raisedUrl('page=1&page_size=20&sort=severity&order=desc&q=zzz')]: () => json(raisedPage([], { total: 0, all: 45, pages: 0 })),
      },
      '/insights/reviews/r1?q=zzz',
    )
    expect(await screen.findByText('No finding matches these filters')).toBeInTheDocument()
    expect(screen.getByText(/The review has 45 findings/)).toBeInTheDocument()
    expect(screen.getByText('0 of 45 findings match these filters.')).toBeInTheDocument()
    expect(screen.queryByText('The review finished and reported no findings')).not.toBeInTheDocument()
  })

  it('says a page past the last has nothing, and does not call it a filter', async () => {
    open(
      {
        'GET /v1/reviews/r1': () => json(review({ findings_total: 6 })),
        [raisedUrl('page=9&page_size=20&sort=severity&order=desc')]: () => json(raisedPage([], { total: 6, all: 6, pages: 1, page: 9 })),
      },
      '/insights/reviews/r1?page=9',
    )
    expect(await screen.findByText('Nothing on this page')).toBeInTheDocument()
    expect(screen.queryByText('No finding matches these filters')).not.toBeInTheDocument()
  })

  it('keeps the review in view and offers to try again when its findings cannot be read', async () => {
    let tries = 0
    open({
      'GET /v1/reviews/r1': () => json(review()),
      [raisedUrl()]: () => (tries++ === 0 ? json({ error: 'could not read the findings' }, 500) : json(raisedPage([{ ...posted, title: 'now it loads' }]))),
    })
    const user = userEvent.setup()
    expect(await screen.findByRole('alert')).toHaveTextContent('could not be loaded')
    expect(screen.getByRole('heading', { name: 'acme/api · pull/337' })).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: /try again/i }))
    expect(await screen.findByText('now it loads')).toBeInTheDocument()
  })

  // The two tables each own their page key, so turning one leaves the other where it was.
  it('keeps the page of the findings and the page of what was not posted apart', async () => {
    const net = open(
      {
        'GET /v1/reviews/r1': () => json(review({ findings_total: 45, withheld: 45, withheld_listed: 45 })),
        [raisedUrl('page=2&page_size=20&sort=severity&order=desc')]: () => json(raisedPage(many(20, 20), { total: 45, all: 45, pages: 3, page: 2 })),
        [withheldUrl('page=3&page_size=20')]: () => json(page([dropped({ title: 'dropped three' })], { total: 45, pages: 3, page: 3 })),
        [withheldUrl('page=2&page_size=20')]: () => json(page([dropped({ title: 'dropped two' })], { total: 45, pages: 3, page: 2 })),
      },
      '/insights/reviews/r1?page=2&np_page=3',
    )
    const user = userEvent.setup()
    await screen.findByText('dropped three')
    const section = screen.getByRole('region', { name: 'Not posted' })
    await user.click(within(section).getAllByRole('button', { name: 'Previous page' })[0])
    expect(await screen.findByText('dropped two')).toBeInTheDocument()
    expect(screen.getByLabelText('address')).toHaveTextContent('page=2')
    expect(screen.getByLabelText('address')).toHaveTextContent('np_page=2')
    expect(net.calls.filter((c) => c.url.includes('/findings')).map((c) => c.url)).toEqual(['/v1/reviews/r1/findings?page=2&page_size=20&sort=severity&order=desc'])
  })
})
