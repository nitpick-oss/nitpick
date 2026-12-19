import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter } from 'react-router'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { json, stubFetch } from '@/test/fetch'
import type { AutoLearning, LearningsRow } from '@/lib/types'
import Learnings, { entriesNote } from './learnings'

const mockSession = vi.hoisted(() => ({ csrf: 'tok', name: 'root', provider: 'oidc', roles: ['insights'] as string[], components: ['insights'] }))
vi.mock('@/lib/session', () => ({ session: mockSession }))
afterEach(() => {
  mockSession.roles = ['insights']
  vi.unstubAllGlobals()
})

const row = (over: Partial<LearningsRow> = {}): LearningsRow => ({
  repo: 'acme/api', at: '2026-12-03T10:00:00Z', commit: 'abc1234', review: 'r1', state: 'retrieved', revision: 'base-1', applicable: 3, retrieved: 2, total: 3, listed: true, ...over,
})
const page = (items: LearningsRow[]) => ({ items, total: items.length, page: 1, page_size: 20, pages: 1 })

function open(path: string, items: LearningsRow[]) {
  const net = stubFetch({})
  vi.stubGlobal('fetch', vi.fn(async (url: string) => { net.calls.push({ method: 'GET', url, headers: {} }); return json(page(items)) }))
  render(
    <MemoryRouter initialEntries={[path]}>
      <Learnings />
    </MemoryRouter>,
  )
  return net
}

describe('the learnings page', () => {
  it('lists each repository with how many learnings it had and how many the run applied', async () => {
    open('/insights/learnings?days=30', [row(), row({ repo: 'acme/web', total: 0, applicable: 0, retrieved: 0, state: 'no applicable entries' })])
    const table = await screen.findByRole('table', { name: 'Learnings by repository' })
    expect(within(table).getByText('acme/api')).toBeInTheDocument()
    expect(within(table).getByText('2 of 3')).toBeInTheDocument()
    expect(within(table).getByText('no applicable entries')).toBeInTheDocument()
  })

  // A reviewer that predates the list sends counts and no entries. That is not a repository whose
  // overlay holds nothing, and a zero would say it is.
  it('says a run that named no entries did not, and does not show it as zero learnings', async () => {
    open('/insights/learnings?days=30', [row({ listed: false, total: 0, applicable: 2, retrieved: 2 })])
    const table = await screen.findByRole('table', { name: 'Learnings by repository' })
    expect(within(table).getByText('Not named')).toBeInTheDocument()
    expect(within(table).queryByText('0')).not.toBeInTheDocument()
  })

  it('shows the entries of the repository asked for, with the approver labelled as reported', async () => {
    open('/insights/learnings?days=30&repo=acme%2Fapi', [
      row({ entries: [{ id: 'a', title: 'Handlers propagate the context', classes: ['correctness'], languages: ['go'], paths: ['internal/http/**'], approved_by: 'maintainer', source_url: 'https://example.test/pull/1' }] }),
    ])
    const entries = await screen.findByRole('table', { name: 'Learnings of acme/api' })
    expect(within(entries).getByText('Handlers propagate the context')).toBeInTheDocument()
    expect(within(entries).getByText('correctness')).toBeInTheDocument()
    expect(within(entries).getByText('maintainer')).toBeInTheDocument()
    expect(within(entries).getByRole('columnheader', { name: 'Reported approver' })).toBeInTheDocument()
    expect(screen.getByText(/The approver is what the run wrote/)).toBeInTheDocument()
  })

  it('links a source in a new tab without letting the page be reached from it', async () => {
    open('/insights/learnings?days=30&repo=acme%2Fapi', [row({ entries: [{ id: 'a', title: 't', source_url: 'https://example.test/pull/1' }] })])
    const link = await screen.findByRole('link', { name: /Source/ })
    expect(link).toHaveAttribute('href', 'https://example.test/pull/1')
    expect(link).toHaveAttribute('target', '_blank')
    expect(link).toHaveAttribute('rel', 'noopener noreferrer')
  })

  // The server keeps only http and https addresses, and the page does not trust that alone: a
  // script address in a response, from a server that does not check, is shown as plain nothing.
  it('does not link an address that is not http or https', async () => {
    open('/insights/learnings?days=30&repo=acme%2Fapi', [row({ entries: [{ id: 'a', title: 't', source_url: 'javascript:alert(1)' }, { id: 'b', title: 'u' }] })])
    await screen.findByRole('table', { name: 'Learnings of acme/api' })
    expect(screen.queryByRole('link', { name: /Source/ })).not.toBeInTheDocument()
  })

  it('says a repository whose overlay holds nothing holds nothing, and not that it did not say', async () => {
    open('/insights/learnings?days=30&repo=acme%2Fapi', [row({ total: 0, entries: [] })])
    expect((await screen.findAllByText('The repository holds no learnings')).length).toBeGreaterThan(0)
  })

  it('says the reviewer predates the list when a repository was asked for and it named none', async () => {
    open('/insights/learnings?days=30&repo=acme%2Fapi', [row({ listed: false, total: 0 })])
    expect(await screen.findByText(/predates the list, so there are counts and no entries/)).toBeInTheDocument()
  })

  it('asks for the repository the address names, so the server sends its entries', async () => {
    const net = open('/insights/learnings?days=30&repo=acme%2Fapi', [row({ entries: [] })])
    await screen.findByRole('table', { name: 'Learnings by repository' })
    expect(net.calls[0].url).toContain('repo=acme%2Fapi')
  })
})

// Rule 10: an empty card is silence, so each way the page can show nothing says why.
describe('when the page has nothing to show', () => {
  it('says so when the repository asked for has no review that reported its learnings', async () => {
    open('/insights/learnings?days=30&repo=acme%2Fmissing', [])
    expect(await screen.findByText(/No review in this period reported the learnings of/)).toBeInTheDocument()
    expect(screen.queryByRole('table', { name: /^Learnings of / })).not.toBeInTheDocument()
  })

  it('does not say that when no repository was asked for', async () => {
    open('/insights/learnings?days=30', [])
    await screen.findByText('No review in this period reported its learnings')
    expect(screen.queryByText(/reported the learnings of/)).not.toBeInTheDocument()
  })

  it('shows the error and a retry when the server cannot answer', async () => {
    stubFetch({
      'GET /v1/insights/learnings?days=30&page=1&page_size=20&sort=repo&order=asc': () => json({ error: 'not found' }, 404),
      'GET /v1/insights/auto-learnings?include_inactive=1': () => json({ items: [] }),
    })
    render(
      <MemoryRouter initialEntries={['/insights/learnings?days=30']}>
        <Learnings />
      </MemoryRouter>,
    )
    expect(await screen.findByRole('button', { name: /retry|try again/i })).toBeInTheDocument()
  })
})

describe('automatic learnings panel', () => {
  const autoEntry: AutoLearning = {
    id: 'al-1',
    repo: 'acme/api',
    kind: 'exception',
    title: 'Ignore style nits in generated client',
    guidance: 'Do not flag generated client style.',
    path: 'gen/client.go',
    class: 'style',
    status: 'active',
    provenance: { signals: 4, people: 3, pull_requests: 3 },
    created_at: '2026-12-01T10:00:00Z',
    expires_at: '2027-03-01T10:00:00Z',
  }

  it('shows provenance and lets an admin revoke an active automatic learning', async () => {
    mockSession.roles = ['insights', 'admin']
    let revoked = false
    const net = stubFetch({
      'GET /v1/insights/learnings?days=30&page=1&page_size=20&sort=repo&order=asc': () => json(page([])),
      'GET /v1/insights/auto-learnings?include_inactive=1': () => json({ items: [{ ...autoEntry, status: revoked ? 'revoked' : 'active' }] }),
      'POST /v1/insights/auto-learnings/al-1/revoke': () => {
        revoked = true
        return json({ status: 'revoked' })
      },
    })
    render(
      <MemoryRouter initialEntries={['/insights/learnings?days=30']}>
        <Learnings />
      </MemoryRouter>,
    )
    const table = await screen.findByRole('table', { name: 'Automatic learnings' })
    expect(within(table).getByText('Ignore style nits in generated client')).toBeInTheDocument()
    expect(within(table).getByText(/4 signals · 3 people · 3 PRs/)).toBeInTheDocument()

    const user = userEvent.setup()
    await user.click(within(table).getByRole('button', { name: 'Revoke' }))
    expect(net.of('POST', '/v1/insights/auto-learnings/al-1/revoke')).toHaveLength(1)
    expect(await within(table).findByText('revoked')).toBeInTheDocument()
  })

  it('hides the revoke button for non-admin viewers', async () => {
    mockSession.roles = ['insights']
    stubFetch({
      'GET /v1/insights/learnings?days=30&page=1&page_size=20&sort=repo&order=asc': () => json(page([])),
      'GET /v1/insights/auto-learnings?include_inactive=1': () => json({ items: [autoEntry] }),
    })
    render(
      <MemoryRouter initialEntries={['/insights/learnings?days=30']}>
        <Learnings />
      </MemoryRouter>,
    )
    const table = await screen.findByRole('table', { name: 'Automatic learnings' })
    expect(within(table).getByText('Ignore style nits in generated client')).toBeInTheDocument()
    expect(within(table).queryByRole('button', { name: 'Revoke' })).not.toBeInTheDocument()
  })

  it('shows an error alert when revoking an automatic learning fails', async () => {
    mockSession.roles = ['insights', 'admin']
    stubFetch({
      'GET /v1/insights/learnings?days=30&page=1&page_size=20&sort=repo&order=asc': () => json(page([])),
      'GET /v1/insights/auto-learnings?include_inactive=1': () => json({ items: [autoEntry] }),
      'POST /v1/insights/auto-learnings/al-1/revoke': () => json({ error: 'server busy' }, 500),
    })
    render(
      <MemoryRouter initialEntries={['/insights/learnings?days=30']}>
        <Learnings />
      </MemoryRouter>,
    )
    const table = await screen.findByRole('table', { name: 'Automatic learnings' })
    const user = userEvent.setup()
    await user.click(within(table).getByRole('button', { name: 'Revoke' }))
    expect(await screen.findByRole('alert')).toBeInTheDocument()
  })
})

describe('what the entries of a repository say about themselves', () => {
  it('names how many of a long overlay it lists, and says what is counted', () => {
    expect(entriesNote(row({ total: 140, entries: Array.from({ length: 100 }, (_, i) => ({ id: String(i), title: 't' })) }))).toBe('100 of 140 learnings')
    expect(entriesNote(row({ total: 3, entries: [{ id: 'a', title: 't' }, { id: 'b', title: 't' }, { id: 'c', title: 't' }] }))).toBe('3 learnings')
    expect(entriesNote(row({ total: 1, entries: [{ id: 'a', title: 't' }] }))).toBe('1 learning')
  })
  it('tells an empty overlay from a report that named no list', () => {
    expect(entriesNote(row({ total: 0, entries: [] }))).toBe('The repository holds no learnings')
    expect(entriesNote(row({ listed: false, total: 0 }))).toBe('This run did not name its entries')
  })
})
