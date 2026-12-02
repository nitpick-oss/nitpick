import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter, Route, Routes } from 'react-router'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { pageNamesForge } from '@/test/forge'
import { json, stubFetch } from '@/test/fetch'
import type { Paged } from '@/lib/api'
import type { FindingRow, Review, ReviewRow } from '@/lib/types'
import Findings from './findings'
import ReviewDetail from './review-detail'
import Reviews from './reviews'

vi.mock('@/lib/session', () => ({ session: { csrf: 'tok', name: 'root', provider: 'oidc', roles: ['insights'], components: ['insights'] } }))
beforeEach(() => pageNamesForge('https://github.com'))
afterEach(() => {
  vi.unstubAllGlobals()
  pageNamesForge(null)
})

const row = (over: Partial<ReviewRow> = {}): ReviewRow => ({ id: 'r1', repo: 'nitpick-oss/nitpick', ref: 'pull/337', commit: 'a1b2c3d4e5f6', result: 'findings', at: '2026-12-01T10:56:00Z', complete: true, findings: 1, errors: 0, ...over })
const page = <T,>(items: T[]): Paged<T> => ({ items, total: items.length, page: 1, page_size: 20, pages: 1 })
const finding = (over: Partial<FindingRow> = {}): FindingRow => ({
  path: 'internal/indent/indent.go', line: 80, end_line: 84, severity: 'critical', class: 'correctness', title: 'shared[:n+1] panics', rationale: 'it runs past the end',
  repo: 'nitpick-oss/nitpick', review_id: 'r1', ref: 'pull/337', commit: 'a1b2c3d4e5f6', at: '2026-12-01T10:56:00Z', ...over,
})

function at(path: string, element: React.ReactNode, route: string) {
  return render(
    <MemoryRouter initialEntries={[path]}>
      <Routes>
        <Route path={route} element={element} />
      </Routes>
    </MemoryRouter>,
  )
}

describe('the reviews table', () => {
  it('opens each review\'s pull request from its own row', async () => {
    stubFetch({ 'GET /v1/reviews?days=30&page=1&page_size=20&sort=at&order=desc': () => json(page([row(), row({ id: 'r2', repo: 'acme/web', ref: 'pull/12' })])) })
    at('/insights/reviews', <Reviews />, '/insights/reviews')
    await screen.findAllByText('nitpick-oss/nitpick')
    const links = screen.getAllByRole('link', { name: /^#\d+/ })
    expect(links.map((l) => l.getAttribute('href'))).toEqual(['https://github.com/nitpick-oss/nitpick/pull/337', 'https://github.com/acme/web/pull/12'])
    expect(screen.getAllByRole('columnheader', { name: /Pull request/ }).length).toBeGreaterThan(0)
  })

  it('shows the ref as it was for a review whose pull request cannot be linked', async () => {
    stubFetch({ 'GET /v1/reviews?days=30&page=1&page_size=20&sort=at&order=desc': () => json(page([row({ ref: 'refs/heads/main' }), row({ id: 'r2', ref: undefined })])) })
    at('/insights/reviews', <Reviews />, '/insights/reviews')
    await screen.findAllByText('nitpick-oss/nitpick')
    expect(screen.queryByRole('link', { name: /^#\d+/ })).toBeNull()
    expect(screen.getByText('refs/heads/main')).toBeInTheDocument()
  })
})

describe('the review page', () => {
  const review = (over: Partial<Review> = {}): Review => ({ id: 'r1', repo: 'nitpick-oss/nitpick', ref: 'pull/337', commit: 'a1b2c3d', at: '2026-12-01T10:56:00Z', result: 'clean', complete: true, findings_total: 0, ...over })
  const open = (r: Review) => {
    stubFetch({ 'GET /v1/reviews/r1': () => json(r) })
    at('/insights/reviews/r1', <ReviewDetail />, '/insights/reviews/:id')
  }

  it('has a button that opens the pull request, beside the result', async () => {
    open(review())
    const link = await screen.findByRole('link', { name: /Open pull request #337/ })
    expect(link).toHaveAttribute('href', 'https://github.com/nitpick-oss/nitpick/pull/337')
    expect(link).toHaveAttribute('target', '_blank')
  })

  it('has no such button for a review with no pull request, or on a server that names no forge', async () => {
    open(review({ ref: undefined }))
    await screen.findByText('The review finished and reported no findings')
    expect(screen.queryByRole('link', { name: /Open pull request/ })).toBeNull()
  })

  it('has no such button when the page names no forge', async () => {
    pageNamesForge(null)
    open(review())
    await screen.findByText('The review finished and reported no findings')
    expect(screen.queryByRole('link', { name: /Open pull request/ })).toBeNull()
  })
})

describe('the findings drawer', () => {
  const FINDINGS = 'GET /v1/insights/findings?days=30&page=1&page_size=20&sort=at&order=desc'
  async function openFirst(rows: FindingRow[]) {
    stubFetch({ [FINDINGS]: () => json(page(rows)), 'GET /v1/insights/facets?days=30': () => json({ repos: [], classes: [], severities: [] }) })
    at('/insights/findings', <Findings />, '/insights/findings')
    await userEvent.setup().click(await screen.findByRole('button', { name: rows[0].title }))
    return await screen.findByRole('dialog')
  }

  it('opens the pull request, and the code at the finding\'s lines on the commit that was reviewed', async () => {
    const drawer = await openFirst([finding()])
    expect(within(drawer).getByRole('link', { name: /Open pull request #337/ })).toHaveAttribute('href', 'https://github.com/nitpick-oss/nitpick/pull/337')
    const code = within(drawer).getByRole('link', { name: /View the code/ })
    expect(code).toHaveAttribute('href', 'https://github.com/nitpick-oss/nitpick/blob/a1b2c3d4e5f6/internal/indent/indent.go#L80-L84')
    expect(code).toHaveAttribute('target', '_blank')
    expect(code.getAttribute('rel')).toContain('noopener')
    expect(within(drawer).getByRole('link', { name: /Open the review/ })).not.toHaveAttribute('target') // the hub's own page stays in the tab
  })

  it('links one line for a finding on one line', async () => {
    const drawer = await openFirst([finding({ end_line: undefined })])
    expect(within(drawer).getByRole('link', { name: /View the code/ })).toHaveAttribute('href', expect.stringMatching(/indent\.go#L80$/))
  })

  // Rule 10: each part that is missing takes away the link that needs it, and only that one.
  it('leaves out the link a missing part would break, and keeps the other', async () => {
    const noRef = await openFirst([finding({ ref: undefined })])
    expect(within(noRef).queryByRole('link', { name: /Open pull request/ })).toBeNull()
    expect(within(noRef).getByRole('link', { name: /View the code/ })).toBeInTheDocument()
  })

  it('leaves out the code link when the commit is not a hash, and keeps the pull request', async () => {
    const drawer = await openFirst([finding({ commit: undefined })])
    expect(within(drawer).queryByRole('link', { name: /View the code/ })).toBeNull()
    expect(within(drawer).getByRole('link', { name: /Open pull request #337/ })).toBeInTheDocument()
  })

  it('never builds a link out of a path that leaves the repository', async () => {
    const drawer = await openFirst([finding({ path: '../../other/repo/secret.go' })])
    expect(within(drawer).queryByRole('link', { name: /View the code/ })).toBeNull()
  })
})
