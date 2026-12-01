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

  it('offers older events only while the server has more, and asks for the ones before the last it showed', async () => {
    const net = stubFetch({
      'GET /v1/admin/audit?limit=50': () => json({ events: [event({ id: 3 }), event({ id: 2, action: 'second' })], next: 2 }),
      'GET /v1/admin/audit?limit=50&before=2': () => json({ events: [event({ id: 1, action: 'oldest' })], next: 0 }),
    })
    const user = userEvent.setup()
    render(<AdminAudit />)
    await user.click(await screen.findByRole('button', { name: 'Load older events' }))
    expect(await screen.findByText('oldest')).toBeInTheDocument()
    expect(screen.getByText('second')).toBeInTheDocument() // the first page is still there
    expect(screen.queryByRole('button', { name: 'Load older events' })).not.toBeInTheDocument()
    expect(net.calls).toHaveLength(2)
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

  it('keeps the events it has and says so when a later page fails', async () => {
    stubFetch({
      'GET /v1/admin/audit?limit=50': () => json({ events: [event({ id: 3 })], next: 3 }),
      'GET /v1/admin/audit?limit=50&before=3': () => json({ error: 'could not read the audit trail' }, 500),
    })
    const user = userEvent.setup()
    render(<AdminAudit />)
    await user.click(await screen.findByRole('button', { name: 'Load older events' }))
    expect(await screen.findByText('The next page could not be loaded.')).toBeInTheDocument()
    expect(screen.getByText('sign_in')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Load older events' })).toBeEnabled()
  })
})
