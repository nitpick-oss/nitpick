import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter } from 'react-router'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { json, stubFetch } from '@/test/fetch'
import AdminNotifications from './notifications'

vi.mock('@/lib/session', () => ({ session: { csrf: 'tok', name: 'root', provider: 'oidc', roles: ['admin'], components: ['access'] } }))
afterEach(() => vi.unstubAllGlobals())

describe('admin notifications page', () => {
  it('renders the masked URL and only sends an explicitly replaced endpoint', async () => {
    const masked = 'https://hooks.slack.com/...abcd'
    const target = { id: 7, name: 'sec-slack', format: 'slack', url: masked, repo_filter: '', events: ['review.high_risk'], enabled: true }
    const path = '/v1/admin/notifications/targets'
    const net = stubFetch({
      [`GET ${path}`]: () => json({ targets: [target] }),
      [`PUT ${path}/7`]: () => json({ target }),
      'GET /v1/admin/notifications/deliveries': () => json({ deliveries: [] }),
    })
    const user = userEvent.setup()
    render(<MemoryRouter><AdminNotifications /></MemoryRouter>)
    expect(await screen.findByText(masked)).toHaveAttribute('title', masked)
    await user.click(screen.getByRole('button', { name: 'Edit sec-slack' }))
    expect(screen.getByLabelText('Endpoint URL')).toHaveValue('')
    await user.click(screen.getByRole('button', { name: 'Save webhook' }))
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    expect(net.of('PUT', `${path}/7`)).toHaveLength(1)
    expect(net.of('PUT', `${path}/7`)[0].body).not.toHaveProperty('url')

    await user.click(await screen.findByRole('button', { name: 'Edit sec-slack' }))
    const replacement = 'https://hooks.example.com/new-endpoint'
    await user.type(screen.getByLabelText('Endpoint URL'), replacement)
    await user.click(screen.getByRole('button', { name: 'Save webhook' }))
    await waitFor(() => expect(net.of('PUT', `${path}/7`)).toHaveLength(2))
    expect(net.of('PUT', `${path}/7`)[1].body).toHaveProperty('url', replacement)
  })

  it('lists targets, sends a test delivery, and shows delivery history', async () => {
    let deliveries = [
      {
        id: 1,
        target_id: 7,
        target_name: 'sec-slack',
        event: 'review.critical_vulnerability',
        repo: 'acme/api',
        status_code: 200,
        ok: true,
        duration_ms: 42,
        delivered_at: '2026-12-19T10:00:00Z',
      },
    ]
    const net = stubFetch({
      'GET /v1/admin/notifications/targets': () =>
        json({
          targets: [
            {
              id: 7,
              name: 'sec-slack',
              format: 'slack',
              url: 'https://hooks.slack.com/services/T0/B0/XX',
              events: ['review.critical_vulnerability'],
              repo_filter: 'acme/*',
              enabled: true,
              secret_set: false,
              created_by: 'oidc:root',
              created_at: '2026-12-18T10:00:00Z',
              updated_at: '2026-12-18T10:00:00Z',
            },
          ],
          formats: ['webhook', 'slack', 'discord', 'teams'],
          events: ['review.high_risk', 'review.incomplete', 'review.critical_vulnerability', 'gateway.spend_cap'],
          has_sealer: true,
        }),
      'GET /v1/admin/notifications/deliveries': () => json({ deliveries }),
      'POST /v1/admin/notifications/targets/7/test': () => {
        const next = {
          id: 2,
          target_id: 7,
          target_name: 'sec-slack',
          event: 'notification.test',
          repo: '',
          status_code: 202,
          ok: true,
          duration_ms: 19,
          delivered_at: '2026-12-19T10:05:00Z',
        }
        deliveries = [next, ...deliveries]
        return json({ delivery: next })
      },
    })

    render(
      <MemoryRouter initialEntries={['/admin/notifications']}>
        <AdminNotifications />
      </MemoryRouter>,
    )

    const targetsTable = await screen.findByRole('table', { name: 'Notification targets' })
    expect(within(targetsTable).getByText('sec-slack')).toBeInTheDocument()

    const user = userEvent.setup()
    await user.click(within(targetsTable).getByRole('button', { name: /Test/i }))
    expect(net.of('POST', '/v1/admin/notifications/targets/7/test')).toHaveLength(1)

    const deliveriesTable = await screen.findByRole('table', { name: 'Notification deliveries' })
    expect(await within(deliveriesTable).findByText('OK (202)')).toBeInTheDocument()
  })
})
