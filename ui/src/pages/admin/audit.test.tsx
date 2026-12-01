import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { json, stubFetch } from '@/test/fetch'
import type { AuditEvent } from '@/lib/types'
import AdminAudit from './audit'

vi.mock('@/lib/session', () => ({ session: { csrf: 'tok', name: 'root', provider: 'oidc', roles: ['admin'], components: ['access'] } }))
afterEach(() => vi.unstubAllGlobals())

const event = (over: Partial<AuditEvent> = {}): AuditEvent => ({
  id: 10, at: '2026-11-30T12:00:00Z', actor: 'oidc:alice', action: 'sign_in', target: '', outcome: 'ok', detail: '', ...over,
})

describe('the audit page', () => {
  it('lists events with who did what and how it ended', async () => {
    stubFetch({
      'GET /v1/admin/audit?limit=50': () =>
        json({
          events: [event({ id: 3, action: 'binding.create', target: 'grant oidc:eng -> read', outcome: 'ok' }), event({ id: 2, actor: '', action: 'binding.delete', outcome: 'denied', detail: "it would remove the caller's own admin role" }), event({ id: 1, outcome: 'error' })],
          next: 0,
        }),
    })
    render(<AdminAudit />)
    await screen.findByText('binding.create')
    const rows = screen.getAllByRole('row')
    expect(within(rows[1]).getByText('grant oidc:eng -> read')).toBeInTheDocument()
    expect(within(rows[1]).getByText('ok')).toBeInTheDocument()
    expect(within(rows[2]).getByText('the server')).toBeInTheDocument() // an event with no actor was the server's own
    expect(within(rows[2]).getByText('denied')).toBeInTheDocument()
    expect(within(rows[3]).getByText('error')).toBeInTheDocument()
  })

  it('moves to the next page, which replaces the first, and asks for the events before the last it showed', async () => {
    const net = stubFetch({
      'GET /v1/admin/audit?limit=50': () => json({ events: [event({ id: 3 }), event({ id: 2, action: 'second' })], next: 2 }),
      'GET /v1/admin/audit?limit=50&before=2': () => json({ events: [event({ id: 1, action: 'oldest' })], next: 0 }),
    })
    const user = userEvent.setup()
    render(<AdminAudit />)
    await screen.findByText('second')
    expect(screen.getAllByRole('button', { name: 'Next page' })[0]).toBeEnabled()
    await user.click(screen.getAllByRole('button', { name: 'Next page' })[0])
    expect(await screen.findByText('oldest')).toBeInTheDocument()
    expect(screen.queryByText('second')).not.toBeInTheDocument() // a page, not a longer list
    expect(screen.getAllByText('Page 2')).toHaveLength(2) // at the top and at the bottom
    for (const next of screen.getAllByRole('button', { name: 'Next page' })) expect(next).toBeDisabled() // zero is the end
    expect(net.calls).toHaveLength(2)
  })

  it('goes back to the page it came from, and to the first page', async () => {
    const net = stubFetch({
      'GET /v1/admin/audit?limit=50': () => json({ events: [event({ id: 3, action: 'newest' })], next: 3 }),
      'GET /v1/admin/audit?limit=50&before=3': () => json({ events: [event({ id: 2, action: 'middle' })], next: 2 }),
      'GET /v1/admin/audit?limit=50&before=2': () => json({ events: [event({ id: 1, action: 'oldest' })], next: 0 }),
    })
    const user = userEvent.setup()
    render(<AdminAudit />)
    await screen.findByText('newest')
    await user.click(screen.getAllByRole('button', { name: 'Next page' })[0])
    await screen.findByText('middle')
    await user.click(screen.getAllByRole('button', { name: 'Next page' })[1]) // the bottom pager works as well
    await screen.findByText('oldest')
    await user.click(screen.getAllByRole('button', { name: 'Previous page' })[0])
    expect(await screen.findByText('middle')).toBeInTheDocument()
    await user.click(screen.getAllByRole('button', { name: 'First page' })[1])
    expect(await screen.findByText('newest')).toBeInTheDocument()
    expect(net.calls.map((c) => c.url)).toEqual(['/v1/admin/audit?limit=50', '/v1/admin/audit?limit=50&before=3', '/v1/admin/audit?limit=50&before=2', '/v1/admin/audit?limit=50&before=3', '/v1/admin/audit?limit=50'])
  })

  // The page asks for a pager at both ends, and the table draws what it is given at both.
  // This one is about the bottom, which a top-only pager would leave unable to move.
  it('has the same working pager at the bottom as at the top', async () => {
    stubFetch({
      'GET /v1/admin/audit?limit=50': () => json({ events: [event({ id: 3 })], next: 3 }),
      'GET /v1/admin/audit?limit=50&before=3': () => json({ events: [event({ id: 2, action: 'second page' })], next: 0 }),
    })
    const user = userEvent.setup()
    render(<AdminAudit />)
    await screen.findByText('sign_in')
    expect(screen.getByRole('navigation', { name: 'Pages, above the table' })).toBeInTheDocument()
    const bottom = screen.getByRole('navigation', { name: 'Pages, below the table' })
    await user.click(within(bottom).getByRole('button', { name: 'Next page' }))
    expect(await screen.findByText('second page')).toBeInTheDocument()
    expect(within(bottom).getByText('Page 2')).toBeInTheDocument()
  })

  it('goes back to the first page when the filter is cleared', async () => {
    stubFetch({
      'GET /v1/admin/audit?limit=50': () => json({ events: [event({ id: 3 })], next: 3 }),
      'GET /v1/admin/audit?limit=50&before=3': () => json({ events: [event({ id: 2, action: 'second page' })], next: 0 }),
      'GET /v1/admin/audit?actor=oidc%3Abob&limit=50': () => json({ events: [event({ id: 9, actor: 'oidc:bob' })], next: 5 }),
      'GET /v1/admin/audit?actor=oidc%3Abob&limit=50&before=5': () => json({ events: [event({ id: 4, actor: 'oidc:bob', action: 'bob page two' })], next: 0 }),
    })
    const user = userEvent.setup()
    render(<AdminAudit />)
    await screen.findByText('sign_in')
    await user.type(screen.getByLabelText('Who'), 'oidc:bob')
    await user.click(screen.getByRole('button', { name: 'Filter' }))
    await screen.findByText('oidc:bob')
    await user.click(screen.getAllByRole('button', { name: 'Next page' })[0])
    await screen.findByText('bob page two')
    await user.click(screen.getByRole('button', { name: 'Clear' }))
    expect(await screen.findByText('sign_in')).toBeInTheDocument()
    expect(screen.getAllByText('Page 1')).toHaveLength(2)
  })

  it('asks for the size chosen, and starts again from the top', async () => {
    const net = stubFetch({
      'GET /v1/admin/audit?limit=50': () => json({ events: [event({ id: 3 })], next: 3 }),
      'GET /v1/admin/audit?limit=50&before=3': () => json({ events: [event({ id: 2, action: 'second page' })], next: 0 }),
      'GET /v1/admin/audit?limit=10': () => json({ events: [event({ id: 3, action: 'ten at a time' })], next: 0 }),
    })
    const user = userEvent.setup()
    render(<AdminAudit />)
    await screen.findByText('sign_in')
    await user.click(screen.getAllByRole('button', { name: 'Next page' })[0])
    await screen.findByText('second page')
    await user.click(screen.getAllByRole('combobox')[0])
    await user.click(await screen.findByRole('option', { name: '10' }))
    expect(await screen.findByText('ten at a time')).toBeInTheDocument()
    expect(screen.getAllByText('Page 1')).toHaveLength(2) // a cursor belongs to one size, so the list restarts
    expect(net.calls.at(-1)?.url).toBe('/v1/admin/audit?limit=10')
  })

  it('asks for nothing until the filter is submitted, then matches what was typed, trimmed', async () => {
    const net = stubFetch({
      'GET /v1/admin/audit?limit=50': () => json({ events: [event({ id: 3 }), event({ id: 2, actor: 'oidc:bob' })], next: 0 }),
      'GET /v1/admin/audit?actor=oidc%3Aalice&action=binding.create&limit=50': () => json({ events: [event({ id: 5, action: 'binding.create' })], next: 0 }),
    })
    const user = userEvent.setup()
    render(<AdminAudit />)
    await screen.findByText('oidc:bob')
    await user.type(screen.getByLabelText('Who'), ' oidc:alice ')
    await user.type(screen.getByLabelText('Action'), 'binding.create')
    expect(net.calls).toHaveLength(1) // typing alone sent nothing
    await user.click(screen.getByRole('button', { name: 'Filter' }))
    await waitFor(() => expect(screen.queryByText('oidc:bob')).not.toBeInTheDocument())
    expect(await screen.findByText('binding.create')).toBeInTheDocument()
    expect(net.calls).toHaveLength(2)
  })

  it('goes back to the whole trail when the filter is cleared', async () => {
    const net = stubFetch({
      'GET /v1/admin/audit?limit=50': () => json({ events: [event({ id: 3 })], next: 0 }),
      'GET /v1/admin/audit?actor=nobody&limit=50': () => json({ events: [], next: 0 }),
    })
    const user = userEvent.setup()
    render(<AdminAudit />)
    await screen.findByText('sign_in')
    await user.type(screen.getByLabelText('Who'), 'nobody')
    await user.click(screen.getByRole('button', { name: 'Filter' }))
    expect(await screen.findByText('No events match')).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'Clear' }))
    expect(await screen.findByText('sign_in')).toBeInTheDocument()
    expect(screen.getByLabelText('Who')).toHaveValue('')
    expect(net.calls).toHaveLength(3)
  })

  // Rule 10: an empty trail and an empty filter result are different facts, and the
  // page must not say the first when it means the second.
  it('tells an empty trail from a filter that matched nothing', async () => {
    stubFetch({ 'GET /v1/admin/audit?limit=50': () => json({ events: [], next: 0 }) })
    render(<AdminAudit />)
    expect(await screen.findByText('No events yet')).toBeInTheDocument()
    expect(screen.queryByText('No events match')).not.toBeInTheDocument()
  })

  it('says what went wrong, and offers to try again, when the trail cannot be read', async () => {
    stubFetch({ 'GET /v1/admin/audit?limit=50': () => json({ error: 'could not read the audit trail' }, 500) })
    render(<AdminAudit />)
    expect(await screen.findByRole('alert')).toHaveTextContent('could not be loaded')
    expect(screen.getByRole('button', { name: /try again/i })).toBeInTheDocument()
  })

  it('keeps the page it has and says so when the next one fails', async () => {
    stubFetch({
      'GET /v1/admin/audit?limit=50': () => json({ events: [event({ id: 3 })], next: 3 }),
      'GET /v1/admin/audit?limit=50&before=3': () => json({ error: 'could not read the audit trail' }, 500),
    })
    const user = userEvent.setup()
    render(<AdminAudit />)
    await screen.findByText('sign_in')
    await user.click(screen.getAllByRole('button', { name: 'Next page' })[0])
    expect(await screen.findByRole('alert')).toHaveTextContent('could not be loaded, so this is the last one that was')
    expect(screen.getByText('sign_in')).toBeInTheDocument()
  })

  // Rule 10: an answer with no cursor cannot be told from the last page. It must be an
  // error, and not a list that stops where it happens to.
  it('reports an answer with no cursor as a failure and not as the last page', async () => {
    stubFetch({ 'GET /v1/admin/audit?limit=50': () => json({ events: [event({ id: 3 })] }) })
    render(<AdminAudit />)
    expect(await screen.findByRole('alert')).toHaveTextContent('could not be loaded')
    expect(screen.queryByText('sign_in')).not.toBeInTheDocument()
  })

  it('goes back to the first page when the filter is submitted', async () => {
    const net = stubFetch({
      'GET /v1/admin/audit?limit=50': () => json({ events: [event({ id: 3 })], next: 3 }),
      'GET /v1/admin/audit?limit=50&before=3': () => json({ events: [event({ id: 2, action: 'second page' })], next: 0 }),
      'GET /v1/admin/audit?actor=oidc%3Abob&limit=50': () => json({ events: [event({ id: 9, actor: 'oidc:bob' })], next: 0 }),
    })
    const user = userEvent.setup()
    render(<AdminAudit />)
    await screen.findByText('sign_in')
    await user.click(screen.getAllByRole('button', { name: 'Next page' })[0])
    await screen.findByText('second page')
    await user.type(screen.getByLabelText('Who'), 'oidc:bob')
    await user.click(screen.getByRole('button', { name: 'Filter' }))
    await waitFor(() => expect(screen.getAllByText('Page 1')).toHaveLength(2)) // the filter's page 2 is not the old page 2
    expect(net.calls.at(-1)?.url).toBe('/v1/admin/audit?actor=oidc%3Abob&limit=50')
  })
})
